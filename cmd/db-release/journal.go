package main

import (
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"
	"github.com/example/mmo-server/internal/dbmigrate"
	"os"
	"path/filepath"
	"regexp"
	"strings"
)

// artifact 是可信发布系统对候选镜像及完整发布单（含结构、配置和环境）的独立兼容性签核。
type artifact struct {
	ID         string `json:"release_id"`
	Image      string `json:"image_sha256"`
	Release    string `json:"release_sha256"`
	Schema     string `json:"schema_mode"`
	Compatible bool   `json:"compatible"`
	Mode       string `json:"mode"`
}
type window struct {
	ID      string `json:"release_id"`
	Stopped bool   `json:"stopped"`
	Point   string `json:"backup_point"`
	Player  string `json:"player_backup"`
	Config  string `json:"config_backup"`
	Log     string `json:"restore_log"`
}

// checkpoint 只保留证据摘要及已验证进度，不写入连接信息。
type checkpoint struct {
	Fingerprint, Image, Release, Mode, Evidence, Inventory, Stage, Tag string
	// Target 绑定双库结构、实例和已完成的内容快照；交接只存审批文件摘要。
	Target, Handover, Predecessor, Successor string
	Player, Config                           int
	Importing, Ready, Finished               bool
}

type journal struct {
	Env, Active, Current, Previous string
	Runs                           map[string]*checkpoint
	file                           string
}

var hexDigest = regexp.MustCompile("^[0-9a-f]{64}$")

// hash 固定为 UTF-8 文件原始字节的 SHA-256。
func hash(raw []byte) string { return fmt.Sprintf("%x", sha256.Sum256(raw)) }

// proof 要求显式的停写、同点双库备份及恢复日志位置，真实停写和可恢复性由操作员签核。
func proof(file, id string) (string, error) {
	data, e := os.ReadFile(file)
	var w window
	if e != nil || dbmigrate.DecodeStrict(data, &w) != nil || w.ID != id || !w.Stopped || strings.TrimSpace(w.Player) == strings.TrimSpace(w.Config) {
		return "", reject(2, "window_evidence", "evidence")
	}
	for _, v := range []string{w.Point, w.Player, w.Config, w.Log} {
		if strings.TrimSpace(v) == "" {
			return "", reject(2, "window_evidence", "evidence")
		}
	}
	return hash(data), nil
}

// verifyArtifact 核对作业选择的不可变镜像、模式、发布单原文和兼容性声明。
func verifyArtifact(o options, r dbmigrate.Release, raw []byte) (string, error) {
	data, e := os.ReadFile(o.artifact)
	var a artifact
	if o.tag != "" && !regexp.MustCompile(`^[a-zA-Z0-9_][a-zA-Z0-9_.-]{0,127}$`).MatchString(o.tag) {
		return "", reject(2, "image_tag", "image-tag")
	}
	if e != nil || dbmigrate.DecodeStrict(data, &a) != nil || a.ID != r.ID || !hexDigest.MatchString(o.image) || a.Image != o.image || a.Release != hash(raw) || a.Schema != "versioned" || !a.Compatible || a.Mode != o.mode || o.mode == "rollback" && r.Content.Import {
		return "", reject(2, "artifact_mismatch", "artifact")
	}
	return hash([]byte(hash(data) + "|" + o.baseline + "|" + o.tag)), nil
}

// openJournal 同一环境串行，覆盖库组交换和切换实例。进程内短锁与持久发布号共同阻止竞争。
func openJournal(root, env string) (*journal, *os.File, error) {
	if err := os.MkdirAll(root, 0700); err != nil {
		return nil, nil, reject(5, "state_io", "state")
	}
	base := filepath.Join(root, hash([]byte(env)))
	f, e := os.OpenFile(base+".lock", os.O_CREATE|os.O_RDWR, 0600)
	if e != nil {
		return nil, nil, reject(5, "state_io", "state")
	}
	if tryLock(f) != nil {
		f.Close()
		return nil, nil, reject(4, "release_busy", "state")
	}
	j := &journal{file: base + ".json", Env: env, Runs: map[string]*checkpoint{}}
	data, e := os.ReadFile(j.file)
	if !errors.Is(e, os.ErrNotExist) {
		if e != nil || json.Unmarshal(data, j) != nil || j.Env != env || j.Runs == nil || j.Active != "" && j.Runs[j.Active] == nil {
			f.Close()
			return nil, nil, reject(5, "state_corrupt", "state")
		}
	}
	return j, f, nil
}

// save 先将证据写入同卷临时文件并刷盘。整份日志原子替换，成功标记和锁归属一起推进。
func (j *journal) save() error {
	fail := reject(5, "state_io", "state")
	f, e := os.CreateTemp(filepath.Dir(j.file), ".pending-*")
	if e != nil {
		return fail
	}
	defer os.Remove(f.Name())
	if e = json.NewEncoder(f).Encode(j); e == nil {
		e = f.Sync()
	}
	if f.Close() != nil || e != nil || os.Rename(f.Name(), j.file) != nil {
		return fail
	}
	return nil
}

// reserve begin 只在双库预检成功后落盘。失败或进程退出都不替其他发布解除维护窗口。
func (j *journal) reserve(o options, r dbmigrate.Release, fingerprint, digest string) (*checkpoint, error) {
	if j.Active != "" && j.Active != r.ID {
		return nil, reject(4, "release_busy", "state")
	}
	c := j.Runs[r.ID]
	if c != nil {
		if c.Fingerprint != fingerprint {
			return nil, reject(2, "release_changed", "release_id")
		}
		if c.Finished || c.Successor != "" || j.Active != r.ID {
			return nil, reject(3, "release_finished", "release_id")
		}
		if o.action == "begin" {
			return nil, reject(4, "release_busy", "state")
		}
	} else {
		if o.action != "begin" {
			return nil, reject(3, "begin_required", "state")
		}
		c = &checkpoint{Fingerprint: fingerprint, Image: o.image, Release: digest, Mode: o.mode, Tag: o.tag, Target: targetHash(r)}
		j.Active = r.ID
		j.Runs[r.ID] = c
	}
	if o.action == "apply" {
		evidence, e := proof(o.evidence, r.ID)
		if e != nil {
			return nil, e
		}
		if c.Evidence != "" && c.Evidence != evidence {
			return nil, reject(2, "evidence_changed", "evidence")
		}
		c.Evidence = evidence
	}
	if o.action == "finish" && (!c.Ready || c.Stage != "ready" || !hexDigest.MatchString(c.Evidence) || c.Target != targetHash(r)) {
		return nil, reject(3, "not_ready", "state")
	}
	return c, nil
}
