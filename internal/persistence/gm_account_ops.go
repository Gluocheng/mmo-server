package persistence

import (
	"context"
	"encoding/hex"
	"errors"
	"math"
	"net/netip"
	"strings"
	"unicode/utf8"

	"github.com/example/mmo-server/internal/code"
	"github.com/example/mmo-server/internal/gmauth"
	"github.com/example/mmo-server/internal/gtime"
	"github.com/example/mmo-server/internal/persistence/model"
	pb "github.com/example/mmo-server/internal/protocolpb/gen"
	"golang.org/x/crypto/scrypt"
	"google.golang.org/protobuf/encoding/protojson"
	"gorm.io/gorm/clause"
)

const gmPasswordRevoke = "account.password.revoke"

// ValidGMPasswordReset 密码按 bcrypt 的字节上限校验，原因按 Unicode 字符计数。
func ValidGMPasswordReset(uid int64, password, reason string) bool {
	password = strings.TrimSpace(password)
	return uid > 0 && utf8.ValidString(password) && len(password) >= 6 && len(password) <= 72 && validGMText(strings.TrimSpace(reason), 256)
}

// GMAccountPasswordReset 仅更新玩家账号。先提交待吊销回执，后续清理失败也不回退密码版本。
func GMAccountPasswordReset(ctx context.Context, route string, req *pb.GmAccountPasswordResetRequest, kick func(int64) error) (*pb.GmAccountPasswordResetResponse, int32) {
	w := newGMWrite(route, gmauth.PermAccountPassword, req.GetRequestId(), req.GetAccess())
	w.uid, w.reason = req.GetUid(), strings.TrimSpace(req.GetReason())
	password := strings.TrimSpace(req.GetNewPassword())
	if !ValidGMPasswordReset(w.uid, password, w.reason) || !ValidGMTargetRequestID(w.requestID, w.access.TargetID) {
		return nil, w.reject(ctx, code.GmBadRequest)
	}
	// 账号使用项目原有 bcrypt 成本。幂等摘要另用本次操作号作盐的慢哈希，避免回执成为快速猜密入口。
	hash, err := hashPassword(password)
	if err != nil {
		return nil, code.GmSessionUnavailable
	}
	digest, err := scrypt.Key([]byte(password), []byte(w.requestID), 1<<15, 8, 1, 32)
	if err != nil {
		return nil, code.GmSessionUnavailable
	}
	out := new(pb.GmAccountPasswordResetResponse)
	completion := int32(code.GmTokenRevokePending)
	result := w.run(ctx, hex.EncodeToString(digest), out, func(tc context.Context) int32 {
		tx := DBFromContext(tc)
		var acc model.Account
		if err := tx.Clauses(clause.Locking{Strength: "UPDATE"}).Select("uid", "nickname", "password_changed_at").Where("uid = ?", w.uid).Take(&acc).Error; err != nil {
			return gmReadCode(err)
		}
		if password == acc.Nickname {
			return code.GmBadRequest
		}
		if acc.PasswordChangedAt == math.MaxInt64 {
			return code.GmSessionUnavailable
		}
		version := max(gtime.Now().Unix(), acc.PasswordChangedAt+1)
		res := tx.Model(&acc).Updates(map[string]any{"password": hash, "password_changed_at": version})
		if res.Error != nil || res.RowsAffected != 1 {
			return code.GmSessionUnavailable
		}
		out.Uid, out.TokenRevoke, out.RequestId = w.uid, "pending", w.requestID
		// 只在首次提交后执行。与并发的显式补偿争用同一行锁，已完成时不再清理新会话。
		AfterCommit(tc, func(cc context.Context) {
			completion = w.finishRevoke(cc, kick)
		})
		return code.GmTokenRevokePending
	})
	if result == code.GmTokenRevokePending {
		switch completion {
		case code.OK:
			out.TokenRevoke = "revoked"
			result = code.OK
		case code.GmOperationPending:
			return nil, code.GmOperationPending
		}
	}
	if result != code.OK && result != code.GmTokenRevokePending {
		return nil, result
	}
	return out, result
}

// GMAccountPasswordRevoke 只补偿该玩家、原目标及原操作号对应的密码重置。已完成的重复请求不再影响新登录。
func GMAccountPasswordRevoke(ctx context.Context, route string, req *pb.GmAccountPasswordRevokeRequest, kick func(int64) error) (*pb.GmAccountPasswordRevokeResponse, int32) {
	w := newGMWrite(route, gmPasswordRevoke, req.GetRequestId(), req.GetAccess())
	w.uid = req.GetUid()
	if w.uid < 1 {
		return nil, w.reject(ctx, code.GmBadRequest)
	}
	result := w.finishRevoke(ctx, kick)
	if result != code.OK {
		return nil, result
	}
	return &pb.GmAccountPasswordRevokeResponse{Uid: w.uid, Revoked: true}, code.OK
}

// finishRevoke 首次清理与原单补偿共享回执行锁。先完成所有可能失败的 SQL 语句，再清理外部会话。
// 踢线和 Redis 操作无法随 SQL 回滚，清理不完整时必须回滚成功审计及预写状态，保留原号补偿。
func (w *gmWrite) finishRevoke(ctx context.Context, kick func(int64) error) int32 {
	explicit := w.op == gmPasswordRevoke
	prepared := false
	result := int32(code.OK)
	err := WithinTx(ctx, func(tc context.Context) error {
		if result = w.verify(tc, gmauth.PermAccountPassword); result != code.OK {
			return errGMWriteRejected
		}
		tx := DBFromContext(tc)
		var rec model.GMOpsReceipt
		err := tx.Clauses(clause.Locking{Strength: "UPDATE"}).Where("request_id = ?", w.requestID).Take(&rec).Error
		if err != nil {
			result = gmReadCode(err)
			return errGMWriteRejected
		}
		var saved pb.GmAccountPasswordResetResponse
		if rec.Op != gmauth.PermAccountPassword || rec.TargetID != w.access.TargetID ||
			rec.NodeID != w.route[strings.LastIndexByte(w.route, '.')+1:] ||
			protojson.Unmarshal([]byte(rec.Response), &saved) != nil || saved.Uid != w.uid || saved.RequestId != w.requestID {
			result = code.GmOperationConflict
			return errGMWriteRejected
		}
		if saved.TokenRevoke == "revoked" && rec.ResultCode == code.OK {
			return nil
		}
		if saved.TokenRevoke != "pending" || rec.ResultCode != code.GmTokenRevokePending {
			return errGMWriteFailed
		}
		var acc model.Account
		if err := tx.Select("nickname").Where("uid = ?", w.uid).Take(&acc).Error; err != nil {
			result = gmReadCode(err)
			return errGMWriteRejected
		}
		// 首次重置的成功审计已随密码提交。只有显式补偿才另记一次吊销审计。
		if explicit {
			if err := tx.Create(w.gmAudit(gmPasswordRevoke, code.OK)).Error; err != nil {
				return errGMWriteFailed
			}
		}
		saved.TokenRevoke = "revoked"
		response, err := protojson.Marshal(&saved)
		if err != nil {
			return errGMWriteFailed
		}
		update := tx.Model(&rec).Updates(map[string]any{"result_code": code.OK, "response": string(response)})
		if update.Error != nil || update.RowsAffected != 1 {
			return errGMWriteFailed
		}
		if err := clearGMAccountSessions(tc, w.uid, acc.Nickname, kick); err != nil {
			result = code.GmTokenRevokePending
			return errGMWriteRejected
		}
		prepared = true
		return nil
	})
	if err == nil {
		return code.OK
	}
	// 清理完成后若未收到 COMMIT 确认，不能声称未提交，也不能在此处自动再踢一次。
	if prepared {
		return code.GmOperationPending
	}
	if errors.Is(err, errGMWriteRejected) && explicit {
		return w.reject(ctx, result)
	}
	return code.GmSessionUnavailable
}

// clearGMAccountSessions 游戏服传入等待所有网关回执的回调。网关和 Redis 互不依赖，
// 一方故障仍要尽量清理另一方，两者均成功后才能完成原单。
func clearGMAccountSessions(parent context.Context, uid int64, nickname string, kick func(int64) error) error {
	var kickErr error
	if kick != nil {
		kickErr = kick(uid)
	}
	if rdb == nil {
		return errGMWriteFailed
	}
	ctx, cancel := opContext(parent)
	defer cancel()
	cacheErr := rdb.Del(ctx, accountNicknameKey(nickname)).Err()
	if cacheErr != nil && ctx.Err() == nil {
		cacheErr = rdb.Del(ctx, accountNicknameKey(nickname)).Err()
	}
	revokeErr := RevokeAllTokensForUIDContext(ctx, uid)
	return errors.Join(kickErr, cacheErr, revokeErr, clearGMLoginFailures(ctx, nickname))
}

// clearGMLoginFailures 旧键按 IP 与昵称组合，不能只清 unknown IP。分批扫描并按字面后缀过滤，避免昵称中的通配符误删他人记录。
func clearGMLoginFailures(ctx context.Context, nickname string) error {
	suffix := ":" + normalizeNickname(nickname)
	prefix := KeyPrefix() + ":login:"
	var cursor uint64
	for {
		keys, next, err := rdb.Scan(ctx, cursor, prefix+"*:*", 256).Result()
		if err != nil {
			return err
		}
		matched := keys[:0]
		for _, key := range keys {
			if !strings.HasPrefix(key, prefix+"fail:") && !strings.HasPrefix(key, prefix+"block:") {
				continue
			}
			base, ok := strings.CutSuffix(key, suffix)
			if !ok {
				continue
			}
			// 昵称允许冒号。按预期后缀截断后，剩余带冒号的来源必须是完整 IPv6 地址，
			// 否则可能是另一个昵称（例如 other:hero）的前半段。
			_, ip, ok := strings.Cut(strings.TrimPrefix(base, prefix), ":")
			if !ok || ip == "" {
				continue
			}
			if strings.Contains(ip, ":") {
				if _, err := netip.ParseAddr(ip); err != nil {
					continue
				}
			}
			matched = append(matched, key)
		}
		if len(matched) > 0 {
			if err := rdb.Del(ctx, matched...).Err(); err != nil {
				return err
			}
		}
		if next == 0 {
			return nil
		}
		cursor = next
	}
}
