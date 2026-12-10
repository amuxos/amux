package bridge

import (
	"database/sql"
	"fmt"
	"strings"
	"time"

	"github.com/rs/zerolog/log"
	_ "modernc.org/sqlite"
)

func (b *bridgeDB) RecordTurnLinks(links []TurnLink) error {
	if b == nil || b.db == nil || len(links) == 0 {
		return nil
	}
	tx, err := b.db.Begin()
	if err != nil {
		return err
	}
	defer tx.Rollback()
	for _, link := range links {
		if strings.TrimSpace(link.MessageID) == "" || strings.TrimSpace(link.TurnID) == "" {
			continue
		}
		at := link.SubmittedAt
		if at.IsZero() {
			at = time.Now()
		}
		var usageAt int64
		if link.usageEventKey != "" {
			usageAt = at.Unix()
		}
		if _, err := tx.Exec(`
			INSERT INTO feishu_turn_links
				(bridge_id, root_msg_id, message_id, open_id, target_id, session_id, session_name, launch_id, turn_id, submitted_at,
				 usage_event_key, usage_session_key, usage_accepted_at)
			VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)
			ON CONFLICT(bridge_id, message_id) DO UPDATE SET
				root_msg_id=excluded.root_msg_id, open_id=excluded.open_id, target_id=excluded.target_id,
				session_id=excluded.session_id, session_name=excluded.session_name,
				launch_id=excluded.launch_id, turn_id=excluded.turn_id,
				submitted_at=excluded.submitted_at,
				usage_event_key=CASE WHEN usage_accepted_at=0 THEN excluded.usage_event_key ELSE usage_event_key END,
				usage_session_key=CASE WHEN usage_accepted_at=0 THEN excluded.usage_session_key ELSE usage_session_key END,
				usage_accepted_at=CASE WHEN usage_accepted_at=0 THEN excluded.usage_accepted_at ELSE usage_accepted_at END`,
			link.BridgeID, link.RootMsgID, link.MessageID, link.OpenID, link.TargetID, link.SessionID,
			link.SessionName, link.LaunchID, link.TurnID, at.Unix(), link.usageEventKey, link.usageSessionKey, usageAt); err != nil {
			return err
		}
		if link.usageUserKey != "" {
			link.recordUsageReceipt(tx, at)
		}
	}
	return tx.Commit()
}

func (link TurnLink) recordUsageReceipt(tx *sql.Tx, at time.Time) {
	// The first durable acknowledgement wins, even after queue promotion,
	// callback retransmission, or loss of the pre-submit statistics write.
	_, err := tx.Exec(`INSERT INTO feishu_usage_events
		(event_key,bridge_id,scope,kind,started_at,occurred_at,session_key,user_key)
		SELECT usage_event_key,bridge_id,?,'input',?,usage_accepted_at,usage_session_key,?
		FROM feishu_turn_links WHERE bridge_id=? AND message_id=? AND usage_event_key=?
		ON CONFLICT(event_key) DO UPDATE SET occurred_at=excluded.occurred_at,session_key=excluded.session_key
		WHERE occurred_at=0`,
		link.usageScope, at.Unix(), link.usageUserKey, link.BridgeID, link.MessageID, link.usageEventKey)
	if err != nil {
		// The hourly job can reconcile a still-pending fact from this receipt.
		log.Warn().Err(err).Msg("bridge: finalize isolated usage receipt")
		return
	}
	// A duplicate ack pointing to another Session is an integrity gap.
	_, err = tx.Exec(`INSERT OR IGNORE INTO feishu_usage_events
		(event_key,bridge_id,scope,kind,started_at,session_key,user_key)
		SELECT 'conflict:' || usage_event_key,bridge_id,?,'gap',?,'',''
		FROM feishu_turn_links WHERE bridge_id=? AND message_id=? AND usage_event_key=? AND usage_session_key<>?`,
		link.usageScope, at.Unix(), link.BridgeID, link.MessageID, link.usageEventKey, link.usageSessionKey)
	if err != nil {
		log.Warn().Err(err).Msg("bridge: mark conflicting isolated usage receipt")
	}
}

// LookupTurnLinks opens the Bridge DB in read-only mode and returns durable
// message-to-turn receipts matching every populated query field.
func LookupTurnLinks(path string, query TurnLinkQuery) ([]TurnLink, error) {
	path = strings.TrimSpace(path)
	if path == "" {
		return nil, fmt.Errorf("bridge db path is required")
	}
	db, err := sql.Open("sqlite", bridgeReadOnlyDSN(path))
	if err != nil {
		return nil, err
	}
	defer db.Close()

	clauses := make([]string, 0, 3)
	args := make([]any, 0, 3)
	if value := strings.TrimSpace(query.MessageID); value != "" {
		clauses = append(clauses, "message_id=?")
		args = append(args, value)
	}
	if value := strings.TrimSpace(query.TurnID); value != "" {
		clauses = append(clauses, "turn_id=?")
		args = append(args, value)
	}
	if value := strings.TrimSpace(query.SessionID); value != "" {
		clauses = append(clauses, "session_id=?")
		args = append(args, value)
	}
	if len(clauses) == 0 {
		return nil, fmt.Errorf("a turn-link query id is required")
	}
	rows, err := db.Query(`SELECT bridge_id, root_msg_id, message_id, open_id, target_id, session_id,
		session_name, launch_id, turn_id, submitted_at FROM feishu_turn_links WHERE `+
		strings.Join(clauses, " AND ")+` ORDER BY submitted_at, message_id`, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var links []TurnLink
	for rows.Next() {
		var link TurnLink
		var submittedAt int64
		if err := rows.Scan(&link.BridgeID, &link.RootMsgID, &link.MessageID, &link.OpenID, &link.TargetID,
			&link.SessionID, &link.SessionName, &link.LaunchID, &link.TurnID, &submittedAt); err != nil {
			return nil, err
		}
		link.SubmittedAt = time.Unix(submittedAt, 0)
		links = append(links, link)
	}
	return links, rows.Err()
}

// LookupOriginChatID resolves the Feishu chat_id associated with a turn's
// root message or session binding by opening the Bridge DB read-only.
// Returns empty string when no matching chat binding exists.
func LookupOriginChatID(path, bridgeID, rootMsgID, targetID, sessionName string) string {
	path = strings.TrimSpace(path)
	bridgeID = strings.TrimSpace(bridgeID)
	if path == "" || bridgeID == "" {
		return ""
	}
	db, err := sql.Open("sqlite", bridgeReadOnlyDSN(path))
	if err != nil {
		return ""
	}
	defer db.Close()

	if root := strings.TrimSpace(rootMsgID); root != "" && !strings.HasPrefix(root, "singleton:") {
		var chatID string
		if err := db.QueryRow(`SELECT chat_id FROM lark_chats WHERE bridge_id=? AND root_msg_id=? AND chat_id<>'' ORDER BY rowid DESC LIMIT 1`, bridgeID, root).Scan(&chatID); err == nil && strings.TrimSpace(chatID) != "" {
			return strings.TrimSpace(chatID)
		}
	}
	if target := strings.TrimSpace(targetID); target != "" && strings.TrimSpace(sessionName) != "" {
		var chatID string
		if err := db.QueryRow(`SELECT chat_id FROM lark_chats WHERE bridge_id=? AND target_id=? AND session_name=? AND chat_id<>'' ORDER BY rowid DESC LIMIT 1`, bridgeID, target, strings.TrimSpace(sessionName)).Scan(&chatID); err == nil && strings.TrimSpace(chatID) != "" {
			return strings.TrimSpace(chatID)
		}
		var replyKind, lastChatID string
		if err := db.QueryRow(`SELECT last_reply_kind, last_reply_chat_id FROM feishu_bot_sessions WHERE bridge_id=? AND target_id=? AND session_name=? AND enabled=1 LIMIT 1`, bridgeID, target, strings.TrimSpace(sessionName)).Scan(&replyKind, &lastChatID); err == nil && replyKind == botSessionReplyGroup && strings.TrimSpace(lastChatID) != "" {
			return strings.TrimSpace(lastChatID)
		}
	}
	return ""
}

func (b *bridgeDB) TurnNotificationRecipients(bridgeID, turnID string) ([]string, error) {
	if b == nil || b.db == nil || strings.TrimSpace(turnID) == "" {
		return nil, nil
	}
	rows, err := b.db.Query(`
		SELECT open_id
		FROM feishu_turn_links
		WHERE bridge_id = ? AND turn_id = ? AND open_id <> ''
		GROUP BY open_id
		ORDER BY MIN(submitted_at), open_id`, strings.TrimSpace(bridgeID), strings.TrimSpace(turnID))
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var recipients []string
	for rows.Next() {
		var openID string
		if err := rows.Scan(&openID); err != nil {
			return nil, err
		}
		if openID = strings.TrimSpace(openID); openID != "" {
			recipients = append(recipients, openID)
		}
	}
	return recipients, rows.Err()
}

func (b *bridgeDB) boundTurnInputs(chat *LarkChat, sessionID, launchID, turnID string) ([]turnInputRef, error) {
	rows, err := b.db.Query(`
		SELECT message_id, open_id
		FROM feishu_turn_links
		WHERE bridge_id = ? AND root_msg_id = ? AND target_id = ? AND session_name = ?
		  AND session_id = ? AND launch_id = ? AND turn_id = ?
		ORDER BY submitted_at, message_id`, chat.BridgeId, chat.RootMsgID, chat.TargetID, chat.SessionName, sessionID, launchID, turnID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var inputs []turnInputRef
	for rows.Next() {
		var input turnInputRef
		if err := rows.Scan(&input.MessageID, &input.OpenID); err != nil {
			return nil, err
		}
		inputs = append(inputs, input)
	}
	return inputs, rows.Err()
}

func (b *bridgeDB) TurnSubmittedAt(bridgeID, turnID string) (time.Time, error) {
	if b == nil || b.db == nil {
		return time.Time{}, nil
	}
	var submittedAt sql.NullInt64
	err := b.db.QueryRow(`SELECT MIN(submitted_at) FROM feishu_turn_links WHERE bridge_id = ? AND turn_id = ?`,
		strings.TrimSpace(bridgeID), strings.TrimSpace(turnID)).Scan(&submittedAt)
	if err == sql.ErrNoRows {
		return time.Time{}, nil
	}
	if err != nil {
		return time.Time{}, err
	}
	if !submittedAt.Valid {
		return time.Time{}, nil
	}
	return time.Unix(submittedAt.Int64, 0), nil
}

func (b *bridgeDB) ClaimTurnNotification(bridgeID, turnID, kind string) (bool, error) {
	if b == nil || b.db == nil {
		return false, nil
	}
	result, err := b.db.Exec(`
		INSERT OR IGNORE INTO feishu_turn_notifications (bridge_id, turn_id, kind, sent_at)
		VALUES (?, ?, ?, ?)`, strings.TrimSpace(bridgeID), strings.TrimSpace(turnID), strings.TrimSpace(kind), time.Now().Unix())
	if err != nil {
		return false, err
	}
	rows, err := result.RowsAffected()
	return rows == 1, err

}

func (b *bridgeDB) ReleaseTurnNotification(bridgeID, turnID, kind string) error {
	if b == nil || b.db == nil {
		return nil
	}
	_, err := b.db.Exec(`DELETE FROM feishu_turn_notifications WHERE bridge_id = ? AND turn_id = ? AND kind = ?`,
		strings.TrimSpace(bridgeID), strings.TrimSpace(turnID), strings.TrimSpace(kind))
	return err
}

func bridgeReadOnlyDSN(path string) string {
	separator := "?"
	if strings.Contains(path, "?") {
		separator = "&"
	}
	return fmt.Sprintf("%s%smode=ro&_pragma=busy_timeout%%3d%d", path, separator, bridgeDBBusyTimeoutMS)
}
