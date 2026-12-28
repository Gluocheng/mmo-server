package persistence

import (
	"context"
	pb "github.com/example/mmo-server/internal/protocolpb/gen"
)

// SendGMMail 仅供原有投递、容量和故障单测直接驱动业务事务。生产入口统一为 ManageMail。
func SendGMMail(ctx context.Context, req *pb.GmMailSendRequest, all bool, notify func(GMMailNotification)) (*pb.GmMailSendResponse, int32) {
	return sendMail(ctx, "gm", req, all, notify, nil)
}

// ResumeGMMailJob 仅供旧的故障注入测试构造没有 Web 身份的历史凭证。
func ResumeGMMailJob(r *pb.GmMailResumeRequest) (*pb.GmMailJobResponse, int32) {
	return resumeGMMailJob(r, nil)
}
