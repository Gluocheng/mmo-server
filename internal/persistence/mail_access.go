package persistence

import (
	"context"
	"errors"
	"fmt"
	"strings"

	"github.com/example/mmo-server/internal/code"
	"github.com/example/mmo-server/internal/dbmigrate"
	"github.com/example/mmo-server/internal/gmauth"
	"github.com/example/mmo-server/internal/gmmail"
	"github.com/example/mmo-server/internal/persistence/model"
	pb "github.com/example/mmo-server/internal/protocolpb/gen"
	"google.golang.org/protobuf/proto"
	"google.golang.org/protobuf/types/known/emptypb"
)

var errMailAccess = errors.New("邮件操作无权限")
var errMailTarget = errors.New("邮件目标不一致")
var errMailUnverified = errors.New("邮件事务尚未通过核验")

// transactionTarget 只使用调用事务的连接。测试替身仅由内存数据库测试助手启用。
func transactionTarget(ctx context.Context) (dbmigrate.PlayerTarget, error) {
	tx, ok := txDBFromContext(ctx)
	if !ok {
		return dbmigrate.PlayerTarget{}, errMailTarget
	}
	if memoryTest && tx.Dialector.Name() == "sqlite" {
		return dbmigrate.PlayerTarget{Environment: "mmo-dev", ID: strings.Repeat("d", 64)}, nil
	}
	return policy.PlayerTargetOn(ctx, tx.Statement.ConnPool)
}

// verifyMailAccess 在两端都按真实账号核对会话快照，并按角色权限点实时判定本次邮件操作。
// 写事务持有共享锁，防止核验后账号被禁用或改角色；旧令牌只保留 job 计数查询规则。
func verifyMailAccess(ctx context.Context, op string, a gmmail.Access) (dbmigrate.PlayerTarget, error) {
	target, err := transactionTarget(ctx)
	if err != nil {
		return target, err
	}
	if a.TargetID != "" && a.TargetID != target.ID {
		return target, errMailTarget
	}
	// 仅机器查询单任务进度允许无账号身份，不读取任何角色权限。
	if a.Token && op == "job" && gmauth.HasTokenPermission(gmauth.MailOpPermission(op)) && a.UserID == 0 && a.Username == "" && a.Role == "" {
		return target, nil
	}

	if a.Token {
		return target, errMailAccess
	}
	tx := DBFromContext(ctx)
	err = verifyGMAccountPermission(tx, a.UserID, a.Username, a.Role, gmauth.MailOpPermission(op))
	// 具名按 playerId 核对收件角色同时涉及玩家资料和邮件。两项权限必须在同一事务当前读均成立。
	if err == nil && op == "player" {
		err = verifyGMAccountPermission(tx, a.UserID, a.Username, a.Role, gmauth.PermPlayerRead)
	}
	if IsGMOpsAccessDenied(err) {
		return target, errMailAccess
	}
	return target, err
}

// mailAccessCode 只有确定拒绝才报告权限或目标冲突，断连与事务不确定统一待核对。
func mailAccessCode(err error) int32 {
	if IsGMOpsUnverified(err) {
		return code.GmSessionUnavailable
	}
	if errors.Is(err, errMailAccess) {
		return code.GmForbidden
	}
	if errors.Is(err, errMailTarget) {
		return code.MailConflict
	}
	if err != nil {
		return code.MailFailed
	}
	return code.OK
}

// CheckMailAccess 由 GM 在转发前以本机实测身份核对会话和玩家库。
func CheckMailAccess(ctx context.Context, op string, a gmmail.Access) (dbmigrate.PlayerTarget, int32) {
	var target dbmigrate.PlayerTarget
	if db == nil {
		return target, code.GmSessionUnavailable
	}
	err := WithinTx(ctx, func(tc context.Context) error {
		var e error
		target, e = verifyMailAccess(tc, op, a)
		return e
	})
	return target, mailAccessCode(err)
}

// mailOperationTx 初次写和提交不明后的回查必须分别在各自的真实事务中验证。
func mailOperationTx(ctx context.Context, op string, a *gmmail.Access, fn func(context.Context) error) error {
	verified := a == nil
	err := WithinTx(ctx, func(tc context.Context) error {
		if a != nil {
			if a.TargetID == "" {
				return errMailTarget
			}
			if _, err := verifyMailAccess(tc, op, *a); err != nil {
				return err
			}
		}
		verified = true
		return fn(tc)
	})
	// 尚未进入业务逻辑的失败不能走丢回执补查，也不能借下一条连接绕过拒绝。
	if !verified && IsGMOpsUnverified(err) {
		return err
	}
	if !verified && !errors.Is(err, errMailAccess) && !errors.Is(err, errMailTarget) {
		return errMailUnverified
	}
	return err
}

// ManageMail 只接受游戏服已核对本节点路由的内部请求。业务参数与校验元数据始终分离。
func ManageMail(ctx context.Context, op string, a gmmail.Access, m proto.Message, notify func(GMMailNotification)) (proto.Message, int32) {
	if a.TargetID == "" || a.Route == "" {
		return nil, code.MailConflict
	}
	switch op {
	case "send", "send-all":
		r, ok := m.(*pb.GmMailSendRequest)
		if !ok || !gmmail.ValidID(r.GetRequestId(), a.TargetID) {
			return nil, code.MailInvalid
		}
		r.Operator = a.Username
		return sendMail(ctx, "gm", r, op == "send-all", notify, &a)
	case "resume":
		r, ok := m.(*pb.GmMailResumeRequest)
		if !ok || !gmmail.ValidID(r.GetRequestId(), a.TargetID) {
			return nil, code.MailInvalid
		}
		r.Operator = a.Username
		return resumeGMMailJob(r, &a)
	}
	var out proto.Message
	var c int32
	err := mailOperationTx(ctx, op, &a, func(tc context.Context) error {
		tx := DBFromContext(tc)
		q, _ := m.(*pb.GmMailQueryRequest)
		switch op {
		case "context":
			out = &emptypb.Empty{}
		case "player":
			p, ok := m.(*pb.GmPlayerQueryRequest)
			if !ok || p.GetPlayerId() <= 0 {
				return ErrMailInvalid
			}
			rec, found, e := GetPlayerByIDContext(tc, p.PlayerId)
			if e != nil {
				return e
			}
			if !found {
				c = code.GmTargetNotFound
				return nil
			}
			out = &pb.GmPlayerQueryResponse{List: []*pb.GmPlayerRecord{rec}}
		case "job":
			out, c = gmMailJob(tx, q)
		case "list":
			out, c = gmMailList(tx, q)
		case "claims":
			out, c = gmMailClaims(tx, q)
		default:
			return ErrMailInvalid
		}
		return nil
	})
	if err != nil {
		return nil, mailAccessCode(err)
	}
	return out, c
}

// RecordMailRejection 只记录明确拒绝，不落正文、任意请求头、凭据或驱动错误。
// 尚未完成身份验证的请求也不能触发延迟连接或向漂移的库写入。
func RecordMailRejection(a gmmail.Access, op, requestID string, playerID, jobID int64, result int32) {
	if db == nil || !gmmail.Write(op) || result == code.OK || result == code.MailFailed || result == code.GmSessionUnavailable {
		return
	}
	_ = WithinTx(context.Background(), func(tc context.Context) error {
		target, e := transactionTarget(tc)
		if e != nil {
			return e
		}
		if a.TargetID != "" && a.TargetID != target.ID {
			return errMailTarget
		}
		if !gmmail.ValidID(requestID, target.ID) {
			requestID = ""
		}
		// HTTP 与 game 拒绝共用此入口，只使用本事务能按编号核实的账号名。
		operator := "anonymous"
		var actor model.GMUser
		if !a.Token && a.UserID > 0 {
			if err := DBFromContext(tc).Select("id", "username").Where("id = ?", a.UserID).Limit(1).Find(&actor).Error; err != nil {
				return err
			}
			if actor.ID > 0 {
				operator = actor.Username
			}
		}
		return DBFromContext(tc).Create(&model.GMOpLog{Operator: operator, Action: "mail." + op + ".reject", TargetPlayerID: playerID, ResultCode: result,
			Detail: fmt.Sprintf("userId=%d targetId=%s requestId=%s jobId=%d", actor.ID, target.ID, requestID, jobID)}).Error
	})
}
