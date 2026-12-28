package dbmigrate

import (
	"errors"
	"fmt"
	"net"

	"github.com/go-sql-driver/mysql"
)

// Diagnostic 只输出稳定的类别、可信对象路径和异常行数，禁止回显驱动文本、SQL 或数据值。
type Diagnostic struct {
	Code       int    `json:"code"`
	Category   string `json:"category,omitempty"`
	Object     string `json:"object,omitempty"`
	Detail     string `json:"error,omitempty"`
	Violations int64  `json:"violations,omitempty"`
	MySQLErrno uint16 `json:"mysql_errno,omitempty"`
}

// failure 仅由本包构造，可传递预先脱敏的诊断。
type failure struct{ Diagnostic }

// Error 返回预先定义的脱敏提示。
func (e *failure) Error() string { return e.Detail }

// refused 创建已分类的拒绝记录，object 只能使用预先核准或已过滤的对象名。
func refused(code int, category, object, detail string) error {
	return &failure{Diagnostic{Code: code, Category: category, Object: object, Detail: detail}}
}

// Refusal 为发布编排生成同一格式的脱敏拒绝。调用方只能传入固定类别和可信对象名。
func Refusal(code int, category, object, detail string) error {
	return refused(code, category, object, detail)
}

// invalid 对应参数或目标绑定错误。
func invalid(category, object, detail string) error { return refused(2, category, object, detail) }

// mismatch 对应版本、结构或数据核验不符。
func mismatch(category, object, detail string) error { return refused(3, category, object, detail) }

// invalidRows 仅报告违规数量，不输出角色、邮件或其他业务行明细。
func invalidRows(object string, n int64) error {
	return &failure{Diagnostic{Code: 3, Category: "invalid_rows", Object: object, Violations: n, Detail: fmt.Sprintf("%s 异常行数 %d", object, n)}}
}

// Diagnose 只提取受控字段。底层错误可能包含凭证和整份迁移脚本，禁止直接序列化。
func Diagnose(err error) Diagnostic {
	if err == nil {
		return Diagnostic{}
	}
	var f *failure
	if errors.As(err, &f) {
		return f.Diagnostic
	}
	d := Diagnostic{Code: 5, Category: "database_error", Object: "mysql", Detail: "数据库操作失败或结果不明，请核实连接、权限和已提交状态"}
	var server *mysql.MySQLError
	var network net.Error
	switch {
	case errors.As(err, &server):
		d.MySQLErrno = server.Number
		switch server.Number {
		case 1044, 1045, 1142, 1143, 1227, 1370:
			d.Category, d.Detail = "access_denied", "数据库拒绝授权，请检查账号和目标库权限"
		case 1049:
			d.Category, d.Object, d.Detail = "database_missing", "database", "数据库不存在"
		}
	case errors.As(err, &network):
		d.Category, d.Object, d.Detail = "connection_error", "mysql.endpoint", "数据库通信失败，请核实连接和提交结果"
	}
	return d
}

// Describe 为只需退出码和简明提示的调用方提供脱敏结果。
func Describe(err error) (int, string) {
	d := Diagnose(err)
	return d.Code, d.Detail
}
