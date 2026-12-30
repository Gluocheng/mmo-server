package gmapp

import (
	"net/http"
	"strconv"

	"github.com/example/mmo-server/internal/code"
	"github.com/example/mmo-server/internal/gmauth"
)

const (
	passwordResetOp        = gmauth.PermAccountPassword
	passwordRevokeOp       = "account.password.revoke"
	passwordPendingMessage = "password updated; token revoke pending"
)

// writePasswordPending 密码已提交时明确返回原操作号和 pending 状态，不携带任何输入密码或故障详情。
func writePasswordPending(w http.ResponseWriter, uid int64, requestID string) {
	writeJSON(w, http.StatusServiceUnavailable, map[string]any{
		"code": code.GmTokenRevokePending, "message": passwordPendingMessage,
		"uid": strconv.FormatInt(uid, 10), "requestId": requestID, "tokenRevoke": "pending",
	})
}
