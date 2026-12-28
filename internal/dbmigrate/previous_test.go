package dbmigrate

import (
	"encoding/json"
	"testing"
)

// TestPreviousReleaseRequired 首次接管也必须明确声明尚无回执，拒绝隐式默认值。
func TestPreviousReleaseRequired(t *testing.T) {
	r, e := ReadRelease("../../migrations/examples/release.json", "isolated-example")
	if e != nil {
		t.Fatal(e)
	}
	r.Content.Import = true
	r.Content.PackageSHA256 = r.Player.SQLSHA256
	r.Content.After = Snapshot{Version: 1, Tables: map[string]TableDigest{"cfg_item": {Rows: 1, SHA256: r.Config.SchemaSHA256}}}
	data, _ := json.Marshal(r)
	var raw map[string]any
	if e = json.Unmarshal(data, &raw); e != nil {
		t.Fatal(e)
	}
	content := raw["content"].(map[string]any)
	for _, tc := range []struct {
		input any
		ok    bool
	}{{"", true}, {nil, false}, {0, false}, {"absent", false}} {
		content["previous_release_id"] = tc.input
		if tc.input == "absent" {
			delete(content, "previous_release_id")
		}
		b, _ := json.Marshal(raw)
		if _, e = ParseRelease(b, r.Env); (e == nil) != tc.ok {
			t.Fatal(tc, e)
		}
	}
}
