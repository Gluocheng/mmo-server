// Package migrations 随二进制分发经评审的 SQL、结构快照与元数据定义。
package migrations

import "embed"

// Files 只包含版本化资源，避免误把样例或运行凭证带入制品。
//
//go:embed player/*.up.sql config/*.up.sql metadata/*.sql manifest/metadata.json manifest/*/*.json
var Files embed.FS
