package main

import (
	"encoding/json"
	"os"
	"strings"

	"github.com/example/mmo-server/internal/dbmigrate"
)

// handover 由独立审批人出具，引用原发布和新制品，禁止根据当前日志自动生成批准。
type handover struct {
	Env         string `json:"env"`
	From        string `json:"from_release_id"`
	Fingerprint string `json:"from_fingerprint"`
	To          string `json:"to_release_id"`
	Release     string `json:"to_release_sha256"`
	Image       string `json:"to_image_sha256"`
	Approved    bool   `json:"approved"`
	Stopped     bool   `json:"stopped"`
	Evidence    string `json:"recovery_evidence"`
}

// targetHash 记录精确双库绑定、配表版本与行摘要、实际归属的末次回执。
// 对导入单取已提交后态；不导入的继任单必须引用同一份回执。
func targetHash(r dbmigrate.Release) string {
	receipt := r.Content.PreviousReleaseID
	if r.Content.Import {
		receipt = r.ID
	}
	b, _ := json.Marshal(struct {
		Player, Config dbmigrate.Binding
		Receipt        string
		Content        dbmigrate.Snapshot
	}{r.Player, r.Config, receipt, r.Content.After})
	return hash(b)
}

// transfer 在原环境锁内验证恢复审批、原单进度和继任单绑定。任一环节失败保留原日志。
func (j *job) transfer(fp, digest string, verify func() error) error {
	raw, e := os.ReadFile(j.handover)
	var a handover
	if e != nil || dbmigrate.DecodeStrict(raw, &a) != nil || !a.Approved || !a.Stopped || strings.TrimSpace(a.Evidence) == "" ||
		a.Env != j.r.Env || a.From == "" || strings.EqualFold(a.From, j.r.ID) || a.To != j.r.ID || a.Release != digest || a.Image != j.image ||
		!hexDigest.MatchString(a.Fingerprint) || j.r.Content.Import || j.baseline != "" {
		return reject(2, "handover_invalid", "handover")
	}
	old := j.book.Runs[a.From]
	if old == nil || j.book.Active != a.From || old.Fingerprint != a.Fingerprint || j.book.Runs[a.To] != nil ||
		old.Finished || !old.Ready || old.Stage != "ready" || old.Successor != "" || !hexDigest.MatchString(old.Evidence) ||
		old.Player != j.r.Player.Version || old.Config != j.r.Config.Version || old.Target != targetHash(j.r) {
		return reject(3, "handover_mismatch", "state")
	}
	// 截止此处只核验了签核文件。双库、历史、回执和背包仍须在当前只读连接实测。
	if e = verify(); e != nil {
		return e
	}
	return j.switchOwner(a, fp, hash(raw))
}

// switchOwner 原子替换整份状态记录，保留旧单证据和原成功指针，不暴露临时无主窗口。
func (j *job) switchOwner(a handover, fp, approval string) error {
	old := j.book.Runs[a.From]
	old.Ready = false
	old.Stage = "superseded"
	old.Successor = a.To
	old.Handover = approval
	j.step = &checkpoint{Fingerprint: fp, Image: j.image, Release: a.Release, Mode: j.mode, Tag: j.tag,
		Target: old.Target, Predecessor: a.From, Handover: approval}
	j.book.Runs[a.To] = j.step
	j.book.Active = a.To
	return j.save("stopped_pending")
}
