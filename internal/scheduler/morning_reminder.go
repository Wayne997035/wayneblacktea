package scheduler

import (
	"fmt"
	"strings"

	"github.com/Wayne997035/wayneblacktea/v2/internal/today"
)

// morningJobNames is what the message calls each watched job; an unknown one
// keeps its own name.
var morningJobNames = map[string]string{
	dailyReviewReminderJobName:        "早上的提醒",
	dailyNotionBriefingJobName:        "Notion 早報",
	dailyPendingProposalsPruneJobName: "每日提案清理",
	weeklyAIConceptReviewJobName:      "每週概念複習",
}

// morningMessage lays out the morning message, "" when there is nothing to say.
// The language is fixed: only the user reads the webhook, and the server does
// not know which one they picked on the web page. A title goes into inline code,
// where Discord reads no formatting, link or mention. [F1224-682]
func morningMessage(m today.Morning, reviews int) string {
	var lines []string
	if len(m.DueToday) > 0 {
		lines = append(lines, "今天到期：")
		for _, title := range m.DueToday {
			lines = append(lines, "• `"+strings.ReplaceAll(title, "`", "'")+"`")
		}
	}
	if m.MoreDue > 0 {
		lines = append(lines, fmt.Sprintf("另外還有 %d 件。", m.MoreDue))
	}
	if reviews > 0 {
		lines = append(lines, fmt.Sprintf("有 %d 個概念該複習了。", reviews))
	}
	if len(m.FailedJobs) > 0 {
		names := make([]string, 0, len(m.FailedJobs))
		for _, job := range m.FailedJobs {
			name := morningJobNames[job]
			if name == "" {
				name = job
			}
			names = append(names, name)
		}
		lines = append(lines, "過去 24 小時沒有成功的排程："+strings.Join(names, "、")+"。")
	}
	return strings.Join(lines, "\n")
}
