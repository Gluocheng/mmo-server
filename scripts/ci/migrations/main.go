// 在仓库根目录离线核对磁盘和实际 db-migrate 制品，绝不读取连接凭证。
package main

import (
	"bytes"
	"fmt"
	"io/fs"
	"os"
	"unicode/utf8"

	"github.com/example/mmo-server/internal/dbmigrate"
	"github.com/example/mmo-server/migrations"
)

// checkFiles 从磁盘遍历，捕获 go:embed 通配符漏收的文件，再反向检查清单是否残缺。
func checkFiles(disk, embedded fs.FS, binary []byte, expected map[string]bool) error {
	for _, root := range []string{"player", "config", "metadata", "manifest"} {
		err := fs.WalkDir(disk, root, func(path string, entry fs.DirEntry, err error) error {
			if err != nil || entry.IsDir() {
				return err
			}
			if !entry.Type().IsRegular() || !expected[path] {
				return fmt.Errorf("非预期迁移资源 %s", path)
			}
			src, err := fs.ReadFile(disk, path)
			if err != nil {
				return err
			}
			if len(src) == 0 || !utf8.Valid(src) || bytes.HasPrefix(src, []byte("\uFEFF")) ||
				bytes.ContainsRune(src, '\r') || src[len(src)-1] != '\n' {
				return fmt.Errorf("要求无 BOM 的 UTF-8 和 LF 结尾 %s", path)
			}
			data, err := fs.ReadFile(embedded, path)
			if err != nil || !bytes.Equal(src, data) || !bytes.Contains(binary, src) {
				return fmt.Errorf("磁盘、embed 与 db-migrate 成品字节不一致 %s", path)
			}
			delete(expected, path)
			return nil
		})
		if err != nil {
			return err
		}
	}
	for path := range expected {
		return fmt.Errorf("迁移资源缺失 %s", path)
	}
	return nil
}

// check 复用正式发布单校验，覆盖两库连续版本、SQL 和结构摘要、元数据脚本合并摘要。
func check(executable string) error {
	if _, err := dbmigrate.ReadRelease("migrations/examples/release.json", "isolated-example"); err != nil {
		return err
	}
	files := map[string]bool{"metadata/history.sql": true, "metadata/imports.sql": true, "manifest/metadata.json": true}
	for _, role := range []string{"player", "config"} {
		versions, err := dbmigrate.Catalog(role)
		if err != nil {
			return err
		}
		for _, v := range versions {
			files[role+"/"+v.File] = true
			files[fmt.Sprintf("manifest/%s/%06d.json", role, v.Version)] = true
		}
	}
	binary, err := os.ReadFile(executable)
	if err != nil {
		return err
	}
	count := len(files)
	if err = checkFiles(os.DirFS("migrations"), migrations.Files, binary, files); err != nil {
		return err
	}
	fmt.Printf("已核对两库共 %d 份 SQL 与清单及其内嵌字节\n", count)
	return nil
}

// main 任何未能完成的检查都阻止制品放行。
func main() {
	if len(os.Args) != 2 {
		fmt.Fprintln(os.Stderr, "需要传入 db-migrate 二进制文件路径")
		os.Exit(2)
	}
	if err := check(os.Args[1]); err != nil {
		fmt.Fprintln(os.Stderr, err)
		os.Exit(1)
	}
}
