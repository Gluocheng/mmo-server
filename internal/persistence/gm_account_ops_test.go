package persistence

import (
	"context"
	"errors"
	"math"
	"strings"
	"testing"

	"github.com/example/mmo-server/internal/code"
	"github.com/example/mmo-server/internal/persistence/model"
	pb "github.com/example/mmo-server/internal/protocolpb/gen"
	"golang.org/x/crypto/bcrypt"
	"google.golang.org/protobuf/proto"
	"gorm.io/gorm"
)

// testResetReceipt 查询原始密码重置回执，验证响应只包含回执和状态，不包含正文。
func testResetReceipt(t *testing.T, tx *gorm.DB, id string, c int32, status string) {
	t.Helper()
	var rec model.GMOpsReceipt
	if err := tx.Where("request_id = ?", id).Take(&rec).Error; err != nil {
		t.Fatal(err)
	}
	if rec.ResultCode != c || rec.Op != "account.password.reset" || !strings.Contains(rec.Response, status) || strings.Contains(rec.Response, "secret") || strings.Contains(rec.Response, "password") || len(rec.ParamsHash) != 64 {
		t.Fatal(rec.ResultCode, rec.Op)
	}
	var logs []model.GMOpLog
	if err := tx.Find(&logs).Error; err != nil {
		t.Fatal(err)
	}
	for _, l := range logs {
		if l.Operator != "admin1" || strings.Contains(l.Detail, "secret") || strings.Contains(l.Detail, id) {
			t.Fatal("审计出现凭据或请求正文")
		}
	}
}

// TestGMPasswordReset 缓存及所有 IP 限制均清除，连续改密即使游戏时钟倒退也严格递增。
func TestGMPasswordReset(t *testing.T) {
	ctx := context.Background()
	tx, a := testGMWrite(t)
	mr := UseRedisForTest(t)
	uid, err := LoginOrCreateAccount("HeroLogin", "old-secret")
	if err != nil {
		t.Fatal(err)
	}
	if err := tx.Model(&model.Account{}).Where("uid=?", uid).Update("password_changed_at", int64(math.MaxInt64-3)).Error; err != nil {
		t.Fatal(err)
	}
	access, _, refresh, _, err := IssueTokenPair(uid, "dev")
	if err != nil {
		t.Fatal(err)
	}
	removed := []string{accountNicknameKey("HeroLogin"), accessTokenKey(access), refreshTokenKey(refresh), uidTokensKey(uid)}
	for _, ip := range []string{"unknown", "127.0.0.1", "::1"} {
		for _, key := range []string{loginFailKey(ip, "HeroLogin"), loginBlockKey(ip, "HeroLogin")} {
			if err := mr.Set(key, "1"); err != nil {
				t.Fatal(err)
			}
			removed = append(removed, key)
		}
	}
	other := loginFailKey("127.0.0.1", "other:herologin")
	if err := mr.Set(other, "1"); err != nil {
		t.Fatal(err)
	}
	kicks := 0
	kick := func(id int64) error {
		if id != uid {
			t.Fatal(id)
		}
		kicks++
		return nil
	}
	r := &pb.GmAccountPasswordResetRequest{Uid: uid, NewPassword: "  new-secret ", Reason: "new-secret", RequestId: testGMID(1), Access: a}
	out, c := GMAccountPasswordReset(ctx, testOpsRoute, r, kick)
	if c != code.OK || out.Uid != uid || out.TokenRevoke != "revoked" || out.RequestId != r.RequestId || kicks != 1 {
		t.Fatal(c, kicks)
	}
	for _, key := range removed {
		if mr.Exists(key) {
			t.Fatal("会话或缓存未清理")
		}
	}
	if !mr.Exists(other) {
		t.Fatal("误删其他账号的失败计数")
	}
	testResetReceipt(t, tx, r.RequestId, code.OK, "revoked")
	var acc model.Account
	if err := tx.First(&acc, uid).Error; err != nil || acc.PasswordChangedAt != math.MaxInt64-2 {
		t.Fatal(acc.PasswordChangedAt, err)
	}
	if cost, err := bcrypt.Cost([]byte(acc.Password)); err != nil || cost != 9 {
		t.Fatal(cost, err)
	}
	if _, err := LoginOrCreateAccount("HeroLogin", "old-secret"); !errors.Is(err, ErrInvalidPassword) {
		t.Fatal(err)
	}
	if id, err := LoginOrCreateAccount("HeroLogin", "new-secret"); err != nil || id != uid {
		t.Fatal(id, err)
	}
	again, c := GMAccountPasswordReset(ctx, testOpsRoute, r, kick)
	if c != code.OK || !proto.Equal(out, again) || kicks != 1 {
		t.Fatal(c, kicks)
	}
	r.NewPassword = "next-secret"
	if _, c := GMAccountPasswordReset(ctx, testOpsRoute, r, kick); c != code.GmOperationConflict {
		t.Fatal(c)
	}
	r.RequestId = testGMID(2)
	if _, c := GMAccountPasswordReset(ctx, testOpsRoute, r, kick); c != code.OK || kicks != 2 {
		t.Fatal(c, kicks)
	}
	if err := tx.First(&acc, uid).Error; err != nil || acc.PasswordChangedAt != math.MaxInt64-1 {
		t.Fatal(acc.PasswordChangedAt, err)
	}
	var gm model.GMUser
	if err := tx.First(&gm, 8).Error; err != nil || gm.PasswordHash != "gm-unchanged" {
		t.Fatal(err)
	}
}

// TestGMPasswordRevokeRetry 断开 Redis 验证已提交版本阻断旧凭证，同号补偿只执行一次。
func TestGMPasswordRevokeRetry(t *testing.T) {
	ctx := context.Background()
	tx, a := testGMWrite(t)
	mr := UseRedisForTest(t)
	uid, err := LoginOrCreateAccount("hero", "old-secret")
	if err != nil {
		t.Fatal(err)
	}
	access, _, refresh, _, err := IssueTokenPair(uid, "device")
	if err != nil {
		t.Fatal(err)
	}
	kicks := 0
	kick := func(int64) error { kicks++; return nil }
	r := &pb.GmAccountPasswordResetRequest{Uid: uid, NewPassword: "new-secret", Reason: "找回密码", RequestId: testGMID(1), Access: a}
	mr.SetError("ERR isolated")
	out, c := GMAccountPasswordReset(ctx, testOpsRoute, r, kick)
	mr.SetError("")
	if c != code.GmTokenRevokePending || out.TokenRevoke != "pending" || kicks != 1 || !mr.Exists(accessTokenKey(access)) {
		t.Fatal(c, kicks)
	}
	testResetReceipt(t, tx, r.RequestId, code.GmTokenRevokePending, "pending")
	if _, _, err := VerifyAccessToken(access, "device"); !errors.Is(err, ErrAccessTokenInvalid) {
		t.Fatal(err)
	}
	if _, _, _, _, _, err := RotateTokenPairByRefreshToken(refresh); !errors.Is(err, ErrRefreshTokenInvalid) {
		t.Fatal(err)
	}
	if _, err := LoginOrCreateAccount("hero", "old-secret"); !errors.Is(err, ErrInvalidPassword) {
		t.Fatal(err)
	}
	if id, err := LoginOrCreateAccount("hero", "new-secret"); err != nil || id != uid {
		t.Fatal(id, err)
	}
	if again, c := GMAccountPasswordReset(ctx, testOpsRoute, r, kick); c != code.GmTokenRevokePending || !proto.Equal(again, out) || kicks != 1 {
		t.Fatal(c, kicks)
	}
	retry := &pb.GmAccountPasswordRevokeRequest{Uid: uid + 1, RequestId: r.RequestId, Access: a}
	if _, c := GMAccountPasswordRevoke(ctx, testOpsRoute, retry, kick); c != code.GmOperationConflict {
		t.Fatal(c)
	}
	retry.Uid = uid
	retry.RequestId = testGMID(2)
	if _, c := GMAccountPasswordRevoke(ctx, testOpsRoute, retry, kick); c != code.GmTargetNotFound {
		t.Fatal(c)
	}
	retry.RequestId = r.RequestId
	if _, c := GMAccountPasswordRevoke(ctx, "other", retry, kick); c != code.GmOperationConflict {
		t.Fatal(c)
	}
	if !mr.Exists(accessTokenKey(access)) || kicks != 1 {
		t.Fatal(kicks)
	}
	if ok, c := GMAccountPasswordRevoke(ctx, testOpsRoute, retry, kick); c != code.OK || !ok.Revoked || ok.Uid != uid || kicks != 2 {
		t.Fatal(c, kicks)
	}
	if mr.Exists(accessTokenKey(access)) || mr.Exists(refreshTokenKey(refresh)) || mr.Exists(accountNicknameKey("hero")) {
		t.Fatal("补偿未清理旧令牌或缓存")
	}
	testResetReceipt(t, tx, r.RequestId, code.OK, "revoked")
	fresh, _, _, _, err := IssueTokenPair(uid, "dev")
	if err != nil {
		t.Fatal(err)
	}
	if _, c := GMAccountPasswordRevoke(ctx, testOpsRoute, retry, kick); c != code.OK || !mr.Exists(accessTokenKey(fresh)) || kicks != 2 {
		t.Fatal(c, kicks)
	}
	if updated, c := GMAccountPasswordReset(ctx, testOpsRoute, r, kick); c != code.OK || updated.TokenRevoke != "revoked" || kicks != 2 {
		t.Fatal(c, kicks)
	}
	for _, action := range []string{"account.password.reset", "account.password.revoke"} {
		var n int64
		if err := tx.Model(&model.GMOpLog{}).Where("action = ? AND target_uid = ?", action, uid).Count(&n).Error; err != nil || n != 1 {
			t.Fatal(n, err)
		}
	}
}

// TestGMPasswordKickFailure 网关回执缺失时 Redis 仍应清理，只有原单补偿收到全部回执才能完成。
func TestGMPasswordKickFailure(t *testing.T) {
	ctx := context.Background()
	tx, access := testGMWrite(t)
	mr := UseRedisForTest(t)
	uid, err := LoginOrCreateAccount("gate-test", "old-secret")
	if err != nil {
		t.Fatal(err)
	}
	old, _, refresh, _, err := IssueTokenPair(uid, "one")
	if err != nil {
		t.Fatal(err)
	}
	req := &pb.GmAccountPasswordResetRequest{Uid: uid, NewPassword: "new-secret", Reason: "找回", RequestId: testGMID(1), Access: access}
	retry := &pb.GmAccountPasswordRevokeRequest{Uid: uid, RequestId: req.RequestId, Access: access}
	calls := 0
	kick := func(id int64) error {
		if id != uid {
			t.Fatal("踢线目标错误")
		}
		calls++
		if calls < 3 {
			return errors.New("网关未应答")
		}
		return nil
	}
	out, rc := GMAccountPasswordReset(ctx, testOpsRoute, req, kick)
	if rc != code.GmTokenRevokePending || out.TokenRevoke != "pending" || mr.Exists(accessTokenKey(old)) || mr.Exists(refreshTokenKey(refresh)) {
		t.Fatal(rc)
	}
	if _, rc := GMAccountPasswordRevoke(ctx, testOpsRoute, retry, kick); rc != code.GmTokenRevokePending || calls != 2 {
		t.Fatal(rc, calls)
	}
	testResetReceipt(t, tx, req.RequestId, code.GmTokenRevokePending, "pending")
	if _, rc := GMAccountPasswordRevoke(ctx, testOpsRoute, retry, kick); rc != code.OK || calls != 3 {
		t.Fatal(rc, calls)
	}
	testResetReceipt(t, tx, req.RequestId, code.OK, "revoked")
	if _, rc := GMAccountPasswordRevoke(ctx, testOpsRoute, retry, kick); rc != code.OK || calls != 3 {
		t.Fatal("完成后重复踢线", rc, calls)
	}
}

// TestGMPasswordRevokeTransaction 依次阻断补偿的审计、回执和外部清理，最后丢失真实提交的应答。
// 同一原单必须可对账，且只有完成前的清理能触碰该账号的令牌和在线连接。
func TestGMPasswordRevokeTransaction(t *testing.T) {
	ctx := context.Background()
	tx, a := testGMWrite(t)
	mr := UseRedisForTest(t)
	const nickname = "revoke-user"
	uid, err := LoginOrCreateAccount(nickname, "old-secret")
	if err != nil {
		t.Fatal(err)
	}
	kicks := 0
	kick := func(id int64) error {
		if id != uid {
			t.Fatal("踢线目标错误")
		}
		kicks++
		return nil
	}
	reset := &pb.GmAccountPasswordResetRequest{Uid: uid, NewPassword: "new-secret", Reason: "找回", RequestId: testGMID(1), Access: a}
	retry := &pb.GmAccountPasswordRevokeRequest{Uid: uid, RequestId: reset.RequestId, Access: a}
	mr.SetError("ERR isolated")
	out, c := GMAccountPasswordReset(ctx, testOpsRoute, reset, kick)
	mr.SetError("")
	if c != code.GmTokenRevokePending || out.GetTokenRevoke() != "pending" || kicks != 1 {
		t.Fatal(c, kicks)
	}
	var before model.Account
	if err := tx.First(&before, uid).Error; err != nil || before.PasswordChangedAt == 0 {
		t.Fatal(err)
	}
	if _, err := LoginOrCreateAccount(nickname, "old-secret"); !errors.Is(err, ErrInvalidPassword) {
		t.Fatal("原密码仍有效或认证失败", err)
	}
	if id, err := LoginOrCreateAccount(nickname, "new-secret"); err != nil || id != uid {
		t.Fatal(id, err)
	}
	access, _, refresh, _, err := IssueTokenPair(uid, "after-reset")
	if err != nil {
		t.Fatal(err)
	}
	checkPending := func() {
		t.Helper()
		testResetReceipt(t, tx, reset.RequestId, code.GmTokenRevokePending, "pending")
		var count int64
		if err := tx.Model(&model.GMOpLog{}).Where("action = ?", gmPasswordRevoke).Count(&count).Error; err != nil || count != 0 {
			t.Fatal("补偿未完成却写入成功审计", count, err)
		}
		for _, key := range []string{accountNicknameKey(nickname), accessTokenKey(access), refreshTokenKey(refresh), uidTokensKey(uid)} {
			if !mr.Exists(key) {
				t.Fatal("预写失败或 Redis 不可用时缓存或令牌已消失")
			}
		}
	}
	checkPending()
	for _, fault := range []string{
		"INSERT ON gm_ops_logs WHEN NEW.action = 'account.password.revoke'",
		"UPDATE ON gm_ops_receipts WHEN NEW.result_code = 0",
	} {
		if err := tx.Exec("CREATE TRIGGER refuse BEFORE " + fault + " BEGIN SELECT RAISE(ABORT,'offline fault'); END").Error; err != nil {
			t.Fatal(err)
		}
		if _, rc := GMAccountPasswordRevoke(ctx, testOpsRoute, retry, kick); rc != code.GmSessionUnavailable || kicks != 1 {
			t.Fatal(fault, rc, kicks)
		}
		if err := tx.Exec("DROP TRIGGER refuse").Error; err != nil {
			t.Fatal(err)
		}
		checkPending()
	}
	mr.SetError("ERR isolated")
	_, c = GMAccountPasswordRevoke(ctx, testOpsRoute, retry, kick)
	mr.SetError("")
	if c != code.GmTokenRevokePending || kicks != 2 {
		t.Fatal(c, kicks)
	}
	checkPending()

	// 复用实际提交后返回错误的连接池，避免把提交前失败误当成确认丢失。
	pool, err := db.DB()
	if err != nil {
		t.Fatal(err)
	}
	orig := db.Statement.ConnPool
	defer func() { db.Statement.ConnPool = orig }()
	fault := &lostResumeAckPool{DB: pool}
	db.Statement.ConnPool = fault
	_, c = GMAccountPasswordRevoke(ctx, testOpsRoute, retry, kick)
	db.Statement.ConnPool = orig
	if !fault.lost || c != code.GmOperationPending || kicks != 3 || mr.Exists(accessTokenKey(access)) || mr.Exists(refreshTokenKey(refresh)) {
		t.Fatal(fault.lost, c, kicks)
	}
	testResetReceipt(t, tx, reset.RequestId, code.OK, "revoked")
	fresh, _, freshRefresh, _, err := IssueTokenPair(uid, "new-session")
	if err != nil {
		t.Fatal(err)
	}
	if r, rc := GMAccountPasswordRevoke(ctx, testOpsRoute, retry, kick); rc != code.OK || !r.GetRevoked() {
		t.Fatal(rc)
	}
	if r, rc := GMAccountPasswordReset(ctx, testOpsRoute, reset, kick); rc != code.OK || r.GetTokenRevoke() != "revoked" {
		t.Fatal(rc)
	}
	if kicks != 3 || !mr.Exists(accessTokenKey(fresh)) || !mr.Exists(refreshTokenKey(freshRefresh)) {
		t.Fatal("已完成的原单影响新会话", kicks)
	}
	var after model.Account
	if err := tx.First(&after, uid).Error; err != nil || before.Password != after.Password || before.PasswordChangedAt != after.PasswordChangedAt {
		t.Fatal("补偿重复修改密码", err)
	}
	var count int64
	if err := tx.Model(&model.GMOpLog{}).Where("action = ?", gmPasswordRevoke).Count(&count).Error; err != nil || count != 1 {
		t.Fatal(count, err)
	}
}

// TestGMPasswordRollback 校验字节边界及审计故障不改变账号、缓存或会话。
func TestGMPasswordRollback(t *testing.T) {
	ctx := context.Background()
	tx, a := testGMWrite(t)
	mr := UseRedisForTest(t)
	uid, err := LoginOrCreateAccount("hero99", "old-secret")
	if err != nil {
		t.Fatal(err)
	}
	r := &pb.GmAccountPasswordResetRequest{Uid: uid, Reason: "找回", RequestId: testGMID(1), Access: a}
	for _, pass := range []string{"12345  ", "hero99", strings.Repeat("字", 25)} {
		r.NewPassword = pass
		if _, c := GMAccountPasswordReset(ctx, testOpsRoute, r, nil); c != code.GmBadRequest {
			t.Fatal(c)
		}
	}
	r.NewPassword = strings.Repeat("字", 24)
	if err := tx.Exec("CREATE TRIGGER no_logs BEFORE INSERT ON gm_ops_logs BEGIN SELECT RAISE(ABORT,'offline fault'); END").Error; err != nil {
		t.Fatal(err)
	}
	kicked := false
	if _, c := GMAccountPasswordReset(ctx, testOpsRoute, r, func(int64) error { kicked = true; return nil }); c != code.GmSessionUnavailable || kicked || !mr.Exists(accountNicknameKey("hero99")) {
		t.Fatal(c, kicked)
	}
	if _, err := LoginOrCreateAccount("hero99", "old-secret"); err != nil {
		t.Fatal(err)
	}
	if err := tx.Exec("DROP TRIGGER no_logs").Error; err != nil {
		t.Fatal(err)
	}
	if _, c := GMAccountPasswordReset(ctx, testOpsRoute, r, nil); c != code.OK {
		t.Fatal(c)
	}
}
