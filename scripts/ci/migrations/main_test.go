package main

import (
	"bytes"
	"testing"
	"testing/fstest"
)

// TestCheckFiles 在内存中制造漂移，不污染其他测试或修改已冻结的迁移。
func TestCheckFiles(t *testing.T) {
	for _, scenario := range []string{"ok", "extra", "missing", "crlf", "bom", "different", "stripped"} {
		t.Run(scenario, func(t *testing.T) {
			disk, embedded := fstest.MapFS{}, fstest.MapFS{}
			expected := map[string]bool{}
			var binary []byte
			for _, name := range []string{"player/1.sql", "config/1.sql", "metadata/history.sql", "manifest/metadata.json"} {
				data := []byte(name + "\n")
				if name == "player/1.sql" {
					switch scenario {
					case "crlf":
						data = []byte(name + "\r\n")
					case "bom":
						data = append([]byte("\uFEFF"), data...)
					}
				}
				disk[name] = &fstest.MapFile{Data: data}
				embedded[name] = &fstest.MapFile{Data: data}
				expected[name] = true
				binary = append(binary, data...)
			}
			switch scenario {
			case "extra":
				disk["player/1.down.sql"] = &fstest.MapFile{Data: []byte("unexpected\n")}
			case "missing":
				expected["manifest/other.json"] = true
			case "different":
				embedded["config/1.sql"] = &fstest.MapFile{Data: []byte("different\n")}
			case "stripped":
				binary = bytes.TrimPrefix(binary, []byte("player/1.sql\n"))
			}
			if err := checkFiles(disk, embedded, binary, expected); (err == nil) != (scenario == "ok") {
				t.Fatalf("资源检查结果不符 %v", err)
			}
		})
	}
}
