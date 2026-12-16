package bridge

import (
	"regexp"
	"strings"

	"github.com/amuxos/amux/internal/config"
)

// foregroundInstructions is the short coordination protocol for a Feishu
// foreground session (singleton or thread/topic chat). It is delivered out of
// band as session system/developer instructions (see sessionSystemInstructions)
// so it applies to every turn; detailed tool usage lives in the amux MCP tool
// descriptions (instance_spawn and background_list/update).
const foregroundInstructions = "[amux 前台协调说明：以当前消息的框架指令为准。已收到 coordination receipt 时仅根据回执答复，不能再次提交。收到 coordination request 时按要求调用 amux.coordinate。进度只读，歧义先问。已受理工作只说工作名称，不要生成或展示任何任务 ID。后台任务完成通知仅对应本次执行，无需轮询，自然语言回复，不要复述编号。]"

// sessionSystemInstructions is the out-of-band instruction block for a Feishu
// chat session: the file-delivery note plus the foreground protocol. It is
// empty when steer_foreground is off; the file-delivery note then keeps its
// earlier per-turn inline delivery.
func (b *Bridge) sessionSystemInstructions(chat *LarkChat) string {
	if b == nil || chat == nil || !b.steerForeground.Load() || chat.RootMsgID == "" {
		return ""
	}
	return strings.TrimSpace(artifactInstructions) + "\n\n" + foregroundInstructions
}

// sessionStartInstructions is the instruction block applied from a new Feishu
// session's first launch (steer_foreground on only).
func (b *Bridge) sessionStartInstructions() string {
	if b == nil || !b.steerForeground.Load() {
		return ""
	}
	return strings.TrimSpace(artifactInstructions) + "\n\n" + foregroundInstructions
}

// setSteerForeground applies the experimental steer/foreground switch live.
// The next submit of each chat sends the matching session instructions: the
// runtime persists them for the next provider launch and, until the running
// launch carries them, appends them inline. Turning the switch off clears them
// for future launches; a running provider keeps its launch-time system prompt
// until the session restarts.
func (b *Bridge) setSteerForeground(on bool) {
	if b == nil {
		return
	}
	b.steerForeground.Store(on)
	config.SetLiveSteerForeground(on)
}

// runningExperimentsSettings is the startup experiment state plus the live
// steer/foreground switch, which the bridge owns at runtime.
func (b *Bridge) runningExperimentsSettings() config.ExperimentsSettings {
	running := config.GetExperimentsSettings()
	if b != nil {
		running.SteerForeground = b.steerForeground.Load()
		running.ShowBackgroundTasks = b.showBackgroundTasks.Load()
		running.MentionTurnInitiator = b.mentionTurnInitiator.Load()
		running.TurnProcessMode = b.currentTurnProcessMode()
		if running.TurnProcessMode == config.FeishuTurnProcessSidebar {
			if viewerURL, _ := b.turnProcessViewerSettings(); viewerURL == "" {
				running.TurnProcessMode = config.FeishuTurnProcessInline
			}
		}
		running.ReplyEndNotification = b.currentReplyEndNotification()
		running.ModelRecoveryQueueWaitSeconds = b.currentModelRecoveryQueueWaitSeconds()
	}
	return running
}

// amuxGuidancePattern matches the bracketed amux protocol blocks the bridge
// appends to model input (current and older wordings).
var amuxGuidancePattern = regexp.MustCompile(`\s*\[amux (?:文件交付|前台协调)说明：[^\]]*\]`)
var amuxCapabilityGuidancePattern = regexp.MustCompile(regexp.QuoteMeta(discoveryContextStart) + `(?s:.*?)` + regexp.QuoteMeta(discoveryContextEnd))
var amuxSourceGuidancePattern = regexp.MustCompile(regexp.QuoteMeta(sourceContextStart) + `(?s:.*?)` + regexp.QuoteMeta(sourceContextEnd))

// stripAmuxGuidance removes bridge-appended protocol text so user-visible
// surfaces (card question header, queue listing, echoes) show only what the
// user typed.
func stripAmuxGuidance(text string) string {
	text = amuxSourceGuidancePattern.ReplaceAllString(text, "")
	text = amuxCapabilityGuidancePattern.ReplaceAllString(text, "")
	text = strings.ReplaceAll(text, artifactInstructions, "")
	text = strings.ReplaceAll(text, "\n\n"+strings.TrimSpace(artifactInstructions)+"\n\n"+foregroundInstructions, "")
	text = strings.ReplaceAll(text, foregroundInstructions, "")
	return strings.TrimRight(amuxGuidancePattern.ReplaceAllString(text, ""), " \t\r\n")
}
