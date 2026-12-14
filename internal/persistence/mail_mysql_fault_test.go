package persistence

import (
	"bufio"
	"context"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"strconv"
	"testing"
	"time"

	"github.com/example/mmo-server/internal/code"
	"github.com/example/mmo-server/internal/persistence/model"
	pb "github.com/example/mmo-server/internal/protocolpb/gen"
	"gorm.io/driver/mysql"
	"gorm.io/gorm"
)

// openMailFaultDB 仅连接显式指定端口和密码的本机隔离测试库。
func openMailFaultDB(t *testing.T) *gorm.DB {
	t.Helper()
	port := os.Getenv("MMO_MAIL_FAULT_PORT")
	if port == "" {
		t.Skip("未启用隔离 MySQL 故障注入")
	}
	n, err := strconv.ParseUint(port, 10, 16)
	password := os.Getenv("MMO_MAIL_FAULT_PASSWORD")
	if err != nil || n == 0 || password == "" {
		t.Fatal("请指定临时库端口和密码")
	}
	dsn := fmt.Sprintf("mail_fault:%s@tcp(127.0.0.1:%d)/mail_tx_fault?parseTime=true&timeout=5s&readTimeout=15s&writeTimeout=5s", password, n)
	store, err := gorm.Open(mysql.Open(dsn), &gorm.Config{})
	if err != nil {
		t.Fatal(err)
	}
	pool, err := store.DB()
	if err != nil {
		t.Fatal(err)
	}
	old := db
	db = store
	t.Cleanup(func() { db = old; pool.Close() })
	return store
}

// TestMailMySQLResume 在独立连接之间竞争同一暂停版本，再模拟下一次恢复的提交回执丢失。
func TestMailMySQLResume(t *testing.T) {
	store := openMailFaultDB(t)
	if err := store.AutoMigrate(&model.Mail{}, &model.MailDeliveryJob{}, &model.MailResumeReceipt{}, &model.GMOpLog{}); err != nil {
		t.Fatal(err)
	}
	id := fmt.Sprintf("resume-%d", time.Now().UnixNano())
	m := model.Mail{Source: "gm", MailType: "gm_all", BusinessID: id}
	if err := store.Create(&m).Error; err != nil {
		t.Fatal(err)
	}
	j := model.MailDeliveryJob{MailID: m.ID, Status: "paused", PauseVersion: 1}
	if err := store.Create(&j).Error; err != nil {
		t.Fatal(err)
	}
	r := &pb.GmMailResumeRequest{JobId: j.ID, Operator: id, Reason: "验证恢复", PauseVersion: 1, RequestId: id}
	results := make(chan int32, 8)
	for range cap(results) {
		go func() { _, c := ResumeGMMailJob(r); results <- c }()
	}
	for range cap(results) {
		if c := <-results; c != code.OK {
			t.Error(c)
		}
	}
	if err := store.Model(&j).Updates(map[string]any{"status": "paused", "pause_version": 2}).Error; err != nil {
		t.Fatal(err)
	}
	r.PauseVersion = 2
	r.RequestId = id + "-2"
	verifyResumeLostAck(t, r)
	var logs []model.GMOpLog
	if err := store.Where("operator=?", id).Find(&logs).Error; err != nil || len(logs) != 2 || logs[0].ResultCode != code.OK || logs[1].ResultCode != code.OK {
		t.Fatal(logs, err)
	}
}

// TestMailMySQLProcessFault 设置 MMO_MAIL_FAULT_PORT、MMO_MAIL_FAULT_PASSWORD 后用 -count=3 连跑，各场景独占角色。
func TestMailMySQLProcessFault(t *testing.T) {
	store := openMailFaultDB(t)
	ctx := context.Background()
	if phase := os.Getenv("MMO_MAIL_FAULT_CHILD"); phase != "" {
		id, err := strconv.ParseInt(os.Getenv("MMO_MAIL_FAULT_ID"), 10, 64)
		if err != nil {
			t.Fatal(err)
		}
		var pm model.PlayerMail
		if err := store.First(&pm, id).Error; err != nil {
			t.Fatal(err)
		}
		// 父进程保持管道打开，子进程到达指定边界后不能自行越过提交点。
		stop := func(context.Context) {
			fmt.Println("mail-fault-ready", phase)
			var b [1]byte
			_, _ = os.Stdin.Read(b[:])
			os.Exit(82)
		}
		err = WithinTx(ctx, func(tc context.Context) error {
			// ClaimMail 复用外层事务，返回时背包、收件状态和流水均已写入。
			if err := ClaimMail(tc, pm.PlayerID, pm.ID, faultPutItems(pm.PlayerID)); err != nil {
				return err
			}
			if phase == "before" {
				stop(tc)
			} else if phase == "after" {
				AfterCommit(tc, stop)
			}
			return nil
		})
		t.Fatal("未在提交边界被强杀", err)
	}

	if err := store.AutoMigrate(&model.Mail{}, &model.MailAttachment{}, &model.PlayerMail{}, &model.MailClaimLog{}, &model.InventoryItem{}); err != nil {
		t.Fatal(err)
	}
	for _, phase := range []string{"before", "after"} {
		t.Run(phase, func(t *testing.T) {
			player := time.Now().UnixNano()
			pm := seedInbox(t, player, fmt.Sprintf("fault-%s-%d", phase, player), nil)
			killMailClaimProcess(t, phase, pm.ID)
			checkFaultClaim(t, pm, phase == "after")
			if phase == "before" {
				if err := ClaimMail(ctx, player, pm.ID, faultPutItems(pm.PlayerID)); err != nil {
					t.Fatal("回滚后重领失败", err)
				}
			}
			if err := ClaimMail(ctx, player, pm.ID, faultPutItems(pm.PlayerID)); !errors.Is(err, ErrMailClaimed) {
				t.Fatal("重放未被拒绝", err)
			}
			checkFaultClaim(t, pm, true)
		})
	}
}

// faultPutItems 将实际附件写进领取事务，便于检查回滚和重放后的道具净增量。
func faultPutItems(player int64) func(context.Context, []model.MailAttachment) error {
	return func(ctx context.Context, items []model.MailAttachment) error {
		for i, item := range items {
			row := model.InventoryItem{PlayerID: player, BagType: 1, Slot: int32(i), ItemID: item.ItemID, Count: item.Count}
			if err := DBFromContext(ctx).Create(&row).Error; err != nil {
				return err
			}
		}
		return nil
	}
}

// killMailClaimProcess 只强杀本次启动的领取进程，超时、提前退出均判失败。
func killMailClaimProcess(t *testing.T, phase string, id int64) {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	cmd := exec.CommandContext(ctx, os.Args[0], "-test.run=^TestMailMySQLProcessFault$")
	cmd.Env = append(os.Environ(), "MMO_MAIL_FAULT_CHILD="+phase, fmt.Sprintf("MMO_MAIL_FAULT_ID=%d", id))
	cmd.Stderr = os.Stderr
	in, err := cmd.StdinPipe()
	if err != nil {
		t.Fatal(err)
	}
	defer in.Close()
	out, err := cmd.StdoutPipe()
	if err != nil {
		t.Fatal(err)
	}
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	scanner := bufio.NewScanner(out)
	for scanner.Scan() {
		if scanner.Text() == "mail-fault-ready "+phase {
			killErr := cmd.Process.Kill()
			waitErr := cmd.Wait()
			var exit *exec.ExitError
			if killErr != nil || !errors.As(waitErr, &exit) || ctx.Err() != nil {
				t.Fatal("强杀失败", killErr, waitErr, ctx.Err())
			}
			return
		}
		t.Log(scanner.Text())
	}
	cancel()
	t.Fatal("未收到提交边界信号", scanner.Err(), cmd.Wait())
}

// checkFaultClaim 先用生产核对逻辑锁读，等待 MySQL 完成断连回滚，再独立检查三处落库结果。
func checkFaultClaim(t *testing.T, pm model.PlayerMail, claimed bool) {
	t.Helper()
	ok, err := BagGrantCommitted(context.Background(), pm.PlayerID, pm.ID, "", nil)
	if err != nil || ok != claimed {
		t.Fatalf("提交核对=%v，预期=%v，错误=%v", ok, claimed, err)
	}
	var row model.PlayerMail
	if err := db.First(&row, pm.ID).Error; err != nil {
		t.Fatal(err)
	}
	if (row.ClaimedAt != nil) != claimed || (row.ReadAt != nil) != claimed || (row.ExpireAt != nil) != claimed {
		t.Fatalf("收件状态异常 %+v", row)
	}
	var logs []model.MailClaimLog
	var bag []model.InventoryItem
	if err := db.Where("player_mail_id = ?", pm.ID).Find(&logs).Error; err != nil {
		t.Fatal(err)
	}
	if err := db.Where("player_id = ?", pm.PlayerID).Find(&bag).Error; err != nil {
		t.Fatal(err)
	}
	if claimed {
		if len(logs) != 1 || logs[0].PlayerID != pm.PlayerID || logs[0].MailID != pm.MailID ||
			len(bag) != 1 || bag[0].ItemID != 1 || bag[0].Count != 2 {
			t.Fatalf("领取结果异常 流水=%+v 背包=%+v", logs, bag)
		}
	} else if len(logs) != 0 || len(bag) != 0 {
		t.Fatalf("回滚残留 流水=%+v 背包=%+v", logs, bag)
	}
	t.Logf("收件编号=%d 已提交=%v 流水=%d 背包=%+v", pm.ID, ok, len(logs), bag)
}
