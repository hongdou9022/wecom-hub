package store

import (
	"crypto/rand"
	"database/sql"
	"encoding/hex"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"time"

	_ "modernc.org/sqlite"
)

// Store wraps the SQLite database and keeps the schema compatible with the Python service.
type Store struct {
	db *sql.DB
}

// User is a WeCom address-book member.
type User struct {
	UserID     string
	Name       string
	RemarkName string
}

// DisplayName returns the H5 remark when set, otherwise the WeCom contact name or userid.
func (u User) DisplayName() string {
	if s := strings.TrimSpace(u.RemarkName); s != "" {
		return s
	}
	if s := strings.TrimSpace(u.Name); s != "" {
		return s
	}
	return u.UserID
}

// Reminder is a row of the reminders table.
type Reminder struct {
	ID           int64
	Creator      string
	TargetUserID string
	TargetName   string
	Content      string
	DueAt        int64
	Repeat       string
	ChatType     string
	ChatID       string
	Status       string
	Retries      int
	CreatedAt    int64
	SentAt       int64
	ConfirmToken string
	ConfirmedAt  int64
	NaggedAt     int64
	EscalatedAt  int64
}

// AddReminderParams carries fields for inserting a reminder.
type AddReminderParams struct {
	Creator      string
	TargetUserID string
	TargetName   string
	Content      string
	DueAt        int64
	Repeat       string
	ChatType     string
	ChatID       string
	ConfirmToken string
}

// H5User is a row of the h5_users table.
type H5User struct {
	UserID     string
	Name       string
	RemarkName string
	PinHash    string
	PinSalt    string
	IsAdmin    bool
	UpdatedAt  int64
}

// DisplayName returns the H5 remark when set, otherwise the WeCom contact name or userid.
func (u H5User) DisplayName() string {
	if s := strings.TrimSpace(u.RemarkName); s != "" {
		return s
	}
	if s := strings.TrimSpace(u.Name); s != "" {
		return s
	}
	return u.UserID
}

// Todo is a row of the todos table.
type Todo struct {
	ID             int64
	Creator        string
	Title          string
	AssigneeUserID string
	AssigneeName   string
	DueDate        string
	RemindTime     string
	LastNotified   string
	Done           bool
	DoneBy         string
	DoneAt         int64
	CreatedAt      int64
}

// AddTodoParams carries fields for inserting a todo.
type AddTodoParams struct {
	Creator        string
	Title          string
	AssigneeUserID string
	AssigneeName   string
	DueDate        string
	RemindTime     string
}

// Template is a message template.
type Template struct {
	ID        int64
	Title     string
	Content   string
	CreatedBy string
	CreatedAt int64
}

// Anniversary is a row of the anniversaries table.
type Anniversary struct {
	ID            int64
	Title         string
	Date          string
	Kind          string
	Note          string
	Creator       string
	CreatedAt     int64
	CalendarType  string
	LunarYear     int
	LunarMonth    int
	LunarDay      int
	IsLeap        bool
	RemindTime    string
	RemindEnabled bool
	LastNotified  string
}

// AddAnniversaryParams carries fields for inserting an anniversary.
type AddAnniversaryParams struct {
	Title         string
	Date          string
	Kind          string
	Note          string
	Creator       string
	CalendarType  string
	LunarYear     int
	LunarMonth    int
	LunarDay      int
	IsLeap        bool
	RemindTime    string
	RemindEnabled bool
}

// AuditLog is a row of the audit_logs table.
type AuditLog struct {
	ID     int64
	TS     int64
	Actor  string
	Action string
	Detail string
}

var schemaStatements = []string{
	`CREATE TABLE IF NOT EXISTS reminders (
		id INTEGER PRIMARY KEY AUTOINCREMENT,
		creator TEXT NOT NULL,
		target_userid TEXT NOT NULL,
		target_name TEXT NOT NULL DEFAULT '',
		content TEXT NOT NULL,
		due_at INTEGER NOT NULL,
		repeat TEXT,
		chattype TEXT NOT NULL DEFAULT 'single',
		chatid TEXT NOT NULL DEFAULT '',
		status TEXT NOT NULL DEFAULT 'pending',
		retries INTEGER NOT NULL DEFAULT 0,
		created_at INTEGER NOT NULL,
		sent_at INTEGER,
		confirm_token TEXT,
		confirmed_at INTEGER,
		nagged_at INTEGER,
		escalated_at INTEGER
	)`,
	`CREATE INDEX IF NOT EXISTS idx_reminders_status_due ON reminders(status, due_at)`,
	`CREATE INDEX IF NOT EXISTS idx_reminders_creator ON reminders(creator)`,
	`CREATE TABLE IF NOT EXISTS h5_users (
		userid TEXT PRIMARY KEY,
		name TEXT NOT NULL DEFAULT '',
		remark_name TEXT NOT NULL DEFAULT '',
		pin_hash TEXT,
		pin_salt TEXT,
		is_admin INTEGER NOT NULL DEFAULT 0,
		updated_at INTEGER NOT NULL
	)`,
	`CREATE TABLE IF NOT EXISTS todos (
		id INTEGER PRIMARY KEY AUTOINCREMENT,
		creator TEXT NOT NULL,
		title TEXT NOT NULL,
		assignee_userid TEXT NOT NULL DEFAULT '',
		assignee_name TEXT NOT NULL DEFAULT '',
		due_date TEXT NOT NULL DEFAULT '',
		remind_time TEXT NOT NULL DEFAULT '',
		last_notified TEXT NOT NULL DEFAULT '',
		done INTEGER NOT NULL DEFAULT 0,
		done_by TEXT NOT NULL DEFAULT '',
		done_at INTEGER,
		created_at INTEGER NOT NULL
	)`,
	`CREATE TABLE IF NOT EXISTS templates (
		id INTEGER PRIMARY KEY AUTOINCREMENT,
		title TEXT NOT NULL,
		content TEXT NOT NULL,
		created_by TEXT NOT NULL DEFAULT 'system',
		created_at INTEGER NOT NULL
	)`,
	`CREATE TABLE IF NOT EXISTS settings (
		key TEXT PRIMARY KEY,
		value TEXT NOT NULL DEFAULT ''
	)`,
	`CREATE TABLE IF NOT EXISTS anniversaries (
		id INTEGER PRIMARY KEY AUTOINCREMENT,
		title TEXT NOT NULL,
		date TEXT NOT NULL,
		kind TEXT NOT NULL DEFAULT 'anniversary',
		note TEXT NOT NULL DEFAULT '',
		creator TEXT NOT NULL DEFAULT '',
		created_at INTEGER NOT NULL,
		calendar_type TEXT NOT NULL DEFAULT 'solar',
		lunar_year INTEGER,
		lunar_month INTEGER,
		lunar_day INTEGER,
		is_leap INTEGER NOT NULL DEFAULT 0,
		remind_time TEXT NOT NULL DEFAULT '09:00',
		remind_enabled INTEGER NOT NULL DEFAULT 1,
		last_notified TEXT NOT NULL DEFAULT ''
	)`,
	`CREATE TABLE IF NOT EXISTS audit_logs (
		id INTEGER PRIMARY KEY AUTOINCREMENT,
		ts INTEGER NOT NULL,
		actor TEXT NOT NULL DEFAULT '',
		action TEXT NOT NULL,
		detail TEXT NOT NULL DEFAULT ''
	)`,
	`CREATE TABLE IF NOT EXISTS wx_bindings (
		openid TEXT PRIMARY KEY,
		userid TEXT NOT NULL UNIQUE,
		bound_at INTEGER NOT NULL
	)`,
}

var defaultTemplates = []struct{ title, content string }{
	{"停水通知", "明天上午 9 点停水，请提前储水。"},
	{"聚餐改时间", "周六家庭聚餐改到晚上 6 点，地点不变。"},
	{"接孩子", "今天放学我去接孩子，不用等。"},
	{"吃药提醒", "到点吃药了，别忘了。"},
	{"交房租", "记得交房租。"},
}

// Open creates/migrates the database and seeds default data.
func Open(path string) (*Store, error) {
	if dir := filepath.Dir(path); dir != "" && dir != "." {
		if err := os.MkdirAll(dir, 0o755); err != nil {
			return nil, err
		}
	}
	db, err := sql.Open("sqlite", path)
	if err != nil {
		return nil, err
	}
	db.SetMaxOpenConns(1)
	if _, err := db.Exec(`PRAGMA busy_timeout = 5000`); err != nil {
		db.Close()
		return nil, err
	}
	s := &Store{db: db}
	if err := s.initSchema(); err != nil {
		db.Close()
		return nil, err
	}
	if err := s.seedTemplates(); err != nil {
		db.Close()
		return nil, err
	}
	return s, nil
}

// Close closes the underlying database.
func (s *Store) Close() error { return s.db.Close() }

func (s *Store) initSchema() error {
	for _, stmt := range schemaStatements {
		if _, err := s.db.Exec(stmt); err != nil {
			return fmt.Errorf("init schema: %w", err)
		}
	}
	migrations := []struct {
		table string
		cols  [][2]string
	}{
		{"reminders", [][2]string{
			{"confirm_token", "TEXT"},
			{"confirmed_at", "INTEGER"},
			{"nagged_at", "INTEGER"},
			{"escalated_at", "INTEGER"},
		}},
		{"h5_users", [][2]string{
			{"remark_name", "TEXT NOT NULL DEFAULT ''"},
		}},
		{"todos", [][2]string{
			{"remind_time", "TEXT"},
			{"last_notified", "TEXT"},
		}},
		{"anniversaries", [][2]string{
			{"calendar_type", "TEXT NOT NULL DEFAULT 'solar'"},
			{"lunar_year", "INTEGER"},
			{"lunar_month", "INTEGER"},
			{"lunar_day", "INTEGER"},
			{"is_leap", "INTEGER NOT NULL DEFAULT 0"},
			{"remind_time", "TEXT NOT NULL DEFAULT '09:00'"},
			{"remind_enabled", "INTEGER NOT NULL DEFAULT 1"},
			{"last_notified", "TEXT"},
		}},
	}
	for _, m := range migrations {
		existing, err := s.tableColumns(m.table)
		if err != nil {
			return err
		}
		for _, c := range m.cols {
			if existing[c[0]] {
				continue
			}
			if _, err := s.db.Exec(fmt.Sprintf("ALTER TABLE %s ADD COLUMN %s %s", m.table, c[0], c[1])); err != nil {
				return fmt.Errorf("migrate %s.%s: %w", m.table, c[0], err)
			}
		}
	}
	return nil
}

func (s *Store) tableColumns(table string) (map[string]bool, error) {
	rows, err := s.db.Query("PRAGMA table_info(" + table + ")")
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	cols := map[string]bool{}
	for rows.Next() {
		var cid int
		var name, ctype string
		var notnull int
		var dflt sql.NullString
		var pk int
		if err := rows.Scan(&cid, &name, &ctype, &notnull, &dflt, &pk); err != nil {
			return nil, err
		}
		cols[name] = true
	}
	return cols, rows.Err()
}

func (s *Store) seedTemplates() error {
	if v, ok := s.GetSetting("templates_seeded"); ok && v == "1" {
		return nil
	}
	var count int
	if err := s.db.QueryRow(`SELECT COUNT(*) FROM templates`).Scan(&count); err != nil {
		return err
	}
	if count == 0 {
		now := time.Now().Unix()
		for _, t := range defaultTemplates {
			if _, err := s.db.Exec(`INSERT INTO templates(title, content, created_by, created_at) VALUES(?,?,?,?)`, t.title, t.content, "system", now); err != nil {
				return err
			}
		}
	}
	return s.SetSetting("templates_seeded", "1")
}

func nullStr(s string) any {
	if s == "" {
		return nil
	}
	return s
}

func nullInt(v int64) any {
	if v == 0 {
		return nil
	}
	return v
}

// ---------- settings ----------

// GetSetting returns the stored value and whether the key exists.
func (s *Store) GetSetting(key string) (string, bool) {
	var v sql.NullString
	err := s.db.QueryRow(`SELECT value FROM settings WHERE key=?`, key).Scan(&v)
	if err != nil {
		return "", false
	}
	return v.String, true
}

// GetSettingOr returns the stored value or def when absent.
func (s *Store) GetSettingOr(key, def string) string {
	if v, ok := s.GetSetting(key); ok && strings.TrimSpace(v) != "" {
		return v
	}
	return def
}

// SetSetting upserts a key/value pair.
func (s *Store) SetSetting(key, value string) error {
	_, err := s.db.Exec(`INSERT INTO settings(key, value) VALUES(?,?)
		ON CONFLICT(key) DO UPDATE SET value=excluded.value`, key, value)
	return err
}

// ---------- reminders ----------

const tokenAlphabet = "abcdefghjkmnpqrstuvwxyz23456789"

func randomToken(n int) string {
	buf := make([]byte, n)
	if _, err := rand.Read(buf); err != nil {
		return fmt.Sprintf("%06d", time.Now().UnixNano()%1000000)[:min(n, 6)]
	}
	out := make([]byte, n)
	for i := range out {
		out[i] = tokenAlphabet[int(buf[i])%len(tokenAlphabet)]
	}
	return string(out)
}

func (s *Store) newConfirmToken() string {
	for i := 0; i < 30; i++ {
		tok := randomToken(5)
		if row, _ := s.GetByConfirmToken(tok); row == nil {
			return tok
		}
	}
	buf := make([]byte, 4)
	_, _ = rand.Read(buf)
	return hex.EncodeToString(buf)
}

func scanReminder(sc interface{ Scan(...any) error }) (*Reminder, error) {
	var r Reminder
	var repeat, chatID, token sql.NullString
	var sent, confirmed, nagged, escalated sql.NullInt64
	err := sc.Scan(&r.ID, &r.Creator, &r.TargetUserID, &r.TargetName, &r.Content, &r.DueAt,
		&repeat, &r.ChatType, &chatID, &r.Status, &r.Retries, &r.CreatedAt, &sent, &token,
		&confirmed, &nagged, &escalated)
	if err != nil {
		return nil, err
	}
	r.Repeat = repeat.String
	r.ChatID = chatID.String
	r.ConfirmToken = token.String
	r.SentAt = sent.Int64
	r.ConfirmedAt = confirmed.Int64
	r.NaggedAt = nagged.Int64
	r.EscalatedAt = escalated.Int64
	return &r, nil
}

const reminderCols = `id, creator, target_userid, target_name, content, due_at, repeat, chattype, chatid,
	status, retries, created_at, sent_at, confirm_token, confirmed_at, nagged_at, escalated_at`

// AddReminder inserts a reminder and returns its id.
func (s *Store) AddReminder(p AddReminderParams) (int64, error) {
	if p.ChatType == "" {
		p.ChatType = "single"
	}
	token := p.ConfirmToken
	if token == "" {
		token = s.newConfirmToken()
	}
	res, err := s.db.Exec(`INSERT INTO reminders(creator, target_userid, target_name, content, due_at, repeat, chattype, chatid, status, retries, created_at, confirm_token)
		VALUES(?,?,?,?,?,?,?,?,'pending',0,?,?)`,
		p.Creator, p.TargetUserID, p.TargetName, p.Content, p.DueAt, nullStr(p.Repeat), p.ChatType, p.ChatID, time.Now().Unix(), token)
	if err != nil {
		return 0, err
	}
	return res.LastInsertId()
}

// GetReminder fetches one reminder by id.
func (s *Store) GetReminder(id int64) *Reminder {
	row, err := scanReminder(s.db.QueryRow(`SELECT `+reminderCols+` FROM reminders WHERE id=?`, id))
	if err != nil {
		return nil
	}
	return row
}

func (s *Store) queryReminders(query string, args ...any) []Reminder {
	rows, err := s.db.Query(query, args...)
	if err != nil {
		return nil
	}
	defer rows.Close()
	var out []Reminder
	for rows.Next() {
		r, err := scanReminder(rows)
		if err != nil {
			continue
		}
		out = append(out, *r)
	}
	return out
}

// ListPendingReminders lists pending reminders; creator empty means all.
func (s *Store) ListPendingReminders(creator string, limit int) []Reminder {
	if creator != "" {
		return s.queryReminders(`SELECT `+reminderCols+` FROM reminders WHERE status='pending' AND creator=? ORDER BY due_at ASC LIMIT ?`, creator, limit)
	}
	return s.queryReminders(`SELECT `+reminderCols+` FROM reminders WHERE status='pending' ORDER BY due_at ASC LIMIT ?`, limit)
}

// ListActiveReminders lists pending and paused reminders.
func (s *Store) ListActiveReminders(creator string, limit int) []Reminder {
	if creator != "" {
		return s.queryReminders(`SELECT `+reminderCols+` FROM reminders WHERE creator=? AND status IN ('pending','paused') ORDER BY due_at ASC LIMIT ?`, creator, limit)
	}
	return s.queryReminders(`SELECT `+reminderCols+` FROM reminders WHERE status IN ('pending','paused') ORDER BY due_at ASC LIMIT ?`, limit)
}

// ListRecentReminders lists newest reminders first.
func (s *Store) ListRecentReminders(creator string, limit int) []Reminder {
	if creator != "" {
		return s.queryReminders(`SELECT `+reminderCols+` FROM reminders WHERE creator=? ORDER BY created_at DESC, id DESC LIMIT ?`, creator, limit)
	}
	return s.queryReminders(`SELECT `+reminderCols+` FROM reminders ORDER BY created_at DESC, id DESC LIMIT ?`, limit)
}

// CountPending counts pending reminders.
func (s *Store) CountPending() int {
	var n int
	_ = s.db.QueryRow(`SELECT COUNT(*) FROM reminders WHERE status='pending'`).Scan(&n)
	return n
}

// UpdateReminder updates editable fields of a reminder.
func (s *Store) UpdateReminder(id int64, targetUserID, targetName, content string, dueAt int64, repeat string) bool {
	res, err := s.db.Exec(`UPDATE reminders SET target_userid=?, target_name=?, content=?, due_at=?, repeat=? WHERE id=?`,
		targetUserID, targetName, content, dueAt, nullStr(repeat), id)
	if err != nil {
		return false
	}
	n, _ := res.RowsAffected()
	return n > 0
}

// CancelReminder cancels a pending/paused reminder; admins can cancel any creator's row.
func (s *Store) CancelReminder(id int64, actor string, isAdmin bool) bool {
	var res sql.Result
	var err error
	if isAdmin {
		res, err = s.db.Exec(`UPDATE reminders SET status='cancelled' WHERE id=? AND status IN ('pending','paused')`, id)
	} else {
		res, err = s.db.Exec(`UPDATE reminders SET status='cancelled' WHERE id=? AND creator=? AND status IN ('pending','paused')`, id, actor)
	}
	if err != nil {
		return false
	}
	n, _ := res.RowsAffected()
	return n > 0
}

// PauseReminder pauses a pending repeating reminder. Callers check ownership.
func (s *Store) PauseReminder(id int64) bool {
	res, err := s.db.Exec(`UPDATE reminders SET status='paused' WHERE id=? AND status='pending' AND repeat IS NOT NULL AND repeat != ''`, id)
	if err != nil {
		return false
	}
	n, _ := res.RowsAffected()
	return n > 0
}

// ResumeReminder resumes a paused reminder with a new due time and clears retries. Callers check ownership.
func (s *Store) ResumeReminder(id int64, nextDue int64) bool {
	res, err := s.db.Exec(`UPDATE reminders SET status='pending', due_at=?, retries=0 WHERE id=? AND status='paused'`, nextDue, id)
	if err != nil {
		return false
	}
	n, _ := res.RowsAffected()
	return n > 0
}

// SetReminderDue updates due_at (used by snooze for one-off reminders).
func (s *Store) SetReminderDue(id int64, dueAt int64) bool {
	res, err := s.db.Exec(`UPDATE reminders SET due_at=? WHERE id=?`, dueAt, id)
	if err != nil {
		return false
	}
	n, _ := res.RowsAffected()
	return n > 0
}

// DueReminders returns pending reminders due at or before now.
func (s *Store) DueReminders(now int64, limit int) []Reminder {
	return s.queryReminders(`SELECT `+reminderCols+` FROM reminders WHERE status='pending' AND due_at<=? ORDER BY due_at ASC, id ASC LIMIT ?`, now, limit)
}

// MarkSent marks a reminder sent at sentAt.
func (s *Store) MarkSent(id int64, sentAt int64) bool {
	_, err := s.db.Exec(`UPDATE reminders SET status='sent', sent_at=? WHERE id=?`, sentAt, id)
	return err == nil
}

// MarkRetry records a failed attempt and reschedules it; returns the resulting status.
func (s *Store) MarkRetry(id int64, retries int, nextDue int64, maxRetries int) string {
	if retries >= maxRetries {
		_, _ = s.db.Exec(`UPDATE reminders SET status='failed', retries=? WHERE id=?`, retries, id)
		return "failed"
	}
	_, _ = s.db.Exec(`UPDATE reminders SET retries=?, due_at=? WHERE id=?`, retries, nextDue, id)
	return "pending"
}

// SetConfirmToken stores a new confirm token for a reminder.
func (s *Store) SetConfirmToken(id int64, token string) error {
	_, err := s.db.Exec(`UPDATE reminders SET confirm_token=? WHERE id=?`, token, id)
	return err
}

// GetByConfirmToken finds a reminder by its confirm short token (any status; status is checked by caller).
func (s *Store) GetByConfirmToken(token string) (*Reminder, error) {
	if strings.TrimSpace(token) == "" {
		return nil, nil
	}
	row, err := scanReminder(s.db.QueryRow(`SELECT `+reminderCols+` FROM reminders WHERE confirm_token=?`, token))
	if errors.Is(err, sql.ErrNoRows) {
		return nil, nil
	}
	return row, err
}

// MarkConfirmed marks a reminder confirmed; returns true if this call confirmed it.
func (s *Store) MarkConfirmed(id int64, confirmedAt int64) bool {
	res, err := s.db.Exec(`UPDATE reminders SET confirmed_at=? WHERE id=? AND confirmed_at IS NULL`, confirmedAt, id)
	if err != nil {
		return false
	}
	n, _ := res.RowsAffected()
	return n > 0
}

// UnconfirmedForNag finds sent, unconfirmed, not-yet-nagged reminders older than before.
func (s *Store) UnconfirmedForNag(before int64, limit int) []Reminder {
	return s.queryReminders(`SELECT `+reminderCols+` FROM reminders WHERE status='sent' AND confirmed_at IS NULL AND nagged_at IS NULL AND sent_at<=? ORDER BY sent_at ASC, id ASC LIMIT ?`, before, limit)
}

// UnconfirmedForEscalate finds sent, unconfirmed, not-yet-escalated reminders where creator != target.
func (s *Store) UnconfirmedForEscalate(before int64, limit int) []Reminder {
	return s.queryReminders(`SELECT `+reminderCols+` FROM reminders WHERE status='sent' AND confirmed_at IS NULL AND escalated_at IS NULL AND creator != target_userid AND sent_at<=? ORDER BY sent_at ASC, id ASC LIMIT ?`, before, limit)
}

// MarkNagged records a nag.
func (s *Store) MarkNagged(id int64, ts int64) {
	_, _ = s.db.Exec(`UPDATE reminders SET nagged_at=? WHERE id=?`, ts, id)
}

// MarkEscalated records an escalation.
func (s *Store) MarkEscalated(id int64, ts int64) {
	_, _ = s.db.Exec(`UPDATE reminders SET escalated_at=? WHERE id=?`, ts, id)
}

// LatestSentForTarget returns the latest sent reminder for target since the given timestamp.
func (s *Store) LatestSentForTarget(target string, since int64) *Reminder {
	row, err := scanReminder(s.db.QueryRow(`SELECT `+reminderCols+` FROM reminders WHERE target_userid=? AND status='sent' AND sent_at>=? ORDER BY sent_at DESC, id DESC LIMIT 1`, target, since))
	if err != nil {
		return nil
	}
	return row
}

// ---------- H5 users ----------

func scanH5User(sc interface{ Scan(...any) error }) (*H5User, error) {
	var u H5User
	var name, remark, hash, salt sql.NullString
	var isAdmin int
	if err := sc.Scan(&u.UserID, &name, &remark, &hash, &salt, &isAdmin, &u.UpdatedAt); err != nil {
		return nil, err
	}
	u.Name = name.String
	u.RemarkName = remark.String
	u.PinHash = hash.String
	u.PinSalt = salt.String
	u.IsAdmin = isAdmin == 1
	return &u, nil
}

// SyncH5Users upserts WeCom contacts into h5_users without touching existing PINs or remark names.
func (s *Store) SyncH5Users(users []User, adminIDs []string) error {
	now := time.Now().Unix()
	hasAdminConfig := len(adminIDs) > 0
	adminSet := map[string]bool{}
	for _, id := range adminIDs {
		adminSet[id] = true
	}
	for _, u := range users {
		u.UserID = strings.TrimSpace(u.UserID)
		if u.UserID == "" {
			continue
		}
		name := strings.TrimSpace(u.Name)
		if name == "" {
			name = u.UserID
		}
		existing := s.GetH5User(u.UserID)
		isAdmin := false
		if hasAdminConfig {
			isAdmin = adminSet[u.UserID]
		}
		if existing == nil {
			_, err := s.db.Exec(`INSERT INTO h5_users(userid, name, pin_hash, pin_salt, is_admin, updated_at) VALUES(?,?,'','',?,?)`,
				u.UserID, name, boolInt(isAdmin), now)
			if err != nil {
				return err
			}
		} else if hasAdminConfig {
			_, err := s.db.Exec(`UPDATE h5_users SET name=?, is_admin=?, updated_at=? WHERE userid=?`, name, boolInt(isAdmin), now, u.UserID)
			if err != nil {
				return err
			}
		} else {
			_, err := s.db.Exec(`UPDATE h5_users SET name=?, updated_at=? WHERE userid=?`, name, now, u.UserID)
			if err != nil {
				return err
			}
		}
	}
	return nil
}

func boolInt(b bool) int {
	if b {
		return 1
	}
	return 0
}

// GetH5User fetches an H5 account.
func (s *Store) GetH5User(userid string) *H5User {
	u, err := scanH5User(s.db.QueryRow(`SELECT userid, name, remark_name, pin_hash, pin_salt, is_admin, updated_at FROM h5_users WHERE userid=?`, userid))
	if err != nil {
		return nil
	}
	return u
}

// ListH5Users lists H5 accounts with admins first.
func (s *Store) ListH5Users() []H5User {
	rows, err := s.db.Query(`SELECT userid, name, remark_name, pin_hash, pin_salt, is_admin, updated_at FROM h5_users ORDER BY is_admin DESC, userid ASC`)
	if err != nil {
		return nil
	}
	defer rows.Close()
	var out []H5User
	for rows.Next() {
		u, err := scanH5User(rows)
		if err != nil {
			continue
		}
		out = append(out, *u)
	}
	return out
}

// SetH5Remark updates an existing member's remark name. An empty remark clears it.
func (s *Store) SetH5Remark(userid, remark string) bool {
	res, err := s.db.Exec(`UPDATE h5_users SET remark_name=?, updated_at=? WHERE userid=?`, strings.TrimSpace(remark), time.Now().Unix(), userid)
	if err != nil {
		return false
	}
	n, _ := res.RowsAffected()
	return n > 0
}

// AttachH5Remarks overlays stored remark names onto a WeCom contact list.
func (s *Store) AttachH5Remarks(users []User) []User {
	if len(users) == 0 {
		return users
	}
	remarks := map[string]string{}
	names := map[string]string{}
	for _, u := range s.ListH5Users() {
		remarks[u.UserID] = u.RemarkName
		names[u.UserID] = u.Name
	}
	out := make([]User, len(users))
	for i, u := range users {
		u.RemarkName = remarks[u.UserID]
		if strings.TrimSpace(u.Name) == "" {
			u.Name = names[u.UserID]
		}
		out[i] = u
	}
	return out
}

// H5DisplayNames maps userid to the current display name stored in h5_users.
func (s *Store) H5DisplayNames() map[string]string {
	out := map[string]string{}
	for _, u := range s.ListH5Users() {
		out[u.UserID] = u.DisplayName()
	}
	return out
}

// SetH5PIN updates an existing user's PIN hash and salt.
func (s *Store) SetH5PIN(userid, hash, salt string) bool {
	res, err := s.db.Exec(`UPDATE h5_users SET pin_hash=?, pin_salt=?, updated_at=? WHERE userid=?`, hash, salt, time.Now().Unix(), userid)
	if err != nil {
		return false
	}
	n, _ := res.RowsAffected()
	return n > 0
}

// ---------- WeChat official-account OAuth bindings ----------

// LookupWXUser maps a WeChat test-account openid to an H5 userid.
func (s *Store) LookupWXUser(openid string) (string, bool) {
	openid = strings.TrimSpace(openid)
	if openid == "" {
		return "", false
	}
	var userid string
	if err := s.db.QueryRow(`SELECT userid FROM wx_bindings WHERE openid=?`, openid).Scan(&userid); err != nil {
		return "", false
	}
	return userid, true
}

// BindWX binds an openid to a userid. One openid cannot be bound to another
// user; binding a new openid for the same user replaces their previous one.
func (s *Store) BindWX(openid, userid string) error {
	openid = strings.TrimSpace(openid)
	userid = strings.TrimSpace(userid)
	if openid == "" || userid == "" {
		return errors.New("openid 和 userid 不能为空")
	}
	tx, err := s.db.Begin()
	if err != nil {
		return err
	}
	defer tx.Rollback()
	var existing string
	err = tx.QueryRow(`SELECT userid FROM wx_bindings WHERE openid=?`, openid).Scan(&existing)
	if err == nil && existing != userid {
		return fmt.Errorf("该微信已绑定其他成员")
	}
	if err != nil && !errors.Is(err, sql.ErrNoRows) {
		return err
	}
	if _, err := tx.Exec(`DELETE FROM wx_bindings WHERE userid=? AND openid<>?`, userid, openid); err != nil {
		return err
	}
	if _, err := tx.Exec(`INSERT INTO wx_bindings(openid, userid, bound_at) VALUES(?,?,?)
		ON CONFLICT(openid) DO UPDATE SET userid=excluded.userid, bound_at=excluded.bound_at`,
		openid, userid, time.Now().Unix()); err != nil {
		return err
	}
	return tx.Commit()
}

// UnbindWXByUserID removes any WeChat binding for a user.
func (s *Store) UnbindWXByUserID(userid string) bool {
	res, err := s.db.Exec(`DELETE FROM wx_bindings WHERE userid=?`, strings.TrimSpace(userid))
	if err != nil {
		return false
	}
	n, _ := res.RowsAffected()
	return n > 0
}

// UnbindWXByOpenID removes the binding for an openid.
func (s *Store) UnbindWXByOpenID(openid string) bool {
	res, err := s.db.Exec(`DELETE FROM wx_bindings WHERE openid=?`, strings.TrimSpace(openid))
	if err != nil {
		return false
	}
	n, _ := res.RowsAffected()
	return n > 0
}

// GetWXBinding returns the latest WeChat binding time for a user.
func (s *Store) GetWXBinding(userid string) (int64, bool) {
	userid = strings.TrimSpace(userid)
	if userid == "" {
		return 0, false
	}
	var boundAt sql.NullInt64
	err := s.db.QueryRow(`SELECT bound_at FROM wx_bindings WHERE userid=? ORDER BY bound_at DESC LIMIT 1`, userid).Scan(&boundAt)
	if err != nil {
		return 0, false
	}
	return boundAt.Int64, true
}

// ListWXBoundUsers returns the set of userids that have a WeChat binding.
func (s *Store) ListWXBoundUsers() map[string]bool {
	out := map[string]bool{}
	rows, err := s.db.Query(`SELECT userid FROM wx_bindings`)
	if err != nil {
		return out
	}
	defer rows.Close()
	for rows.Next() {
		var uid string
		if err := rows.Scan(&uid); err == nil && uid != "" {
			out[uid] = true
		}
	}
	return out
}

// ---------- todos ----------

const todoCols = `id, creator, title, assignee_userid, assignee_name, due_date, remind_time, last_notified, done, done_by, done_at, created_at`

func scanTodo(sc interface{ Scan(...any) error }) (*Todo, error) {
	var t Todo
	var assigneeID, assigneeName, dueDate, remindTime, lastNotified, doneBy sql.NullString
	var done int
	var doneAt sql.NullInt64
	if err := sc.Scan(&t.ID, &t.Creator, &t.Title, &assigneeID, &assigneeName, &dueDate, &remindTime, &lastNotified, &done, &doneBy, &doneAt, &t.CreatedAt); err != nil {
		return nil, err
	}
	t.AssigneeUserID = assigneeID.String
	t.AssigneeName = assigneeName.String
	t.DueDate = dueDate.String
	t.RemindTime = remindTime.String
	t.LastNotified = lastNotified.String
	t.Done = done == 1
	t.DoneBy = doneBy.String
	t.DoneAt = doneAt.Int64
	return &t, nil
}

// AddTodo inserts a todo.
func (s *Store) AddTodo(p AddTodoParams) (int64, error) {
	res, err := s.db.Exec(`INSERT INTO todos(creator, title, assignee_userid, assignee_name, due_date, remind_time, done, created_at)
		VALUES(?,?,?,?,?,?,0,?)`, p.Creator, p.Title, p.AssigneeUserID, p.AssigneeName, p.DueDate, p.RemindTime, time.Now().Unix())
	if err != nil {
		return 0, err
	}
	return res.LastInsertId()
}

// GetTodo fetches a todo by id.
func (s *Store) GetTodo(id int64) *Todo {
	t, err := scanTodo(s.db.QueryRow(`SELECT `+todoCols+` FROM todos WHERE id=?`, id))
	if err != nil {
		return nil
	}
	return t
}

// ListTodos lists todos; openOnly skips done items.
func (s *Store) ListTodos(openOnly bool) []Todo {
	q := `SELECT ` + todoCols + ` FROM todos`
	if openOnly {
		q += ` WHERE done=0`
	}
	q += ` ORDER BY done ASC, COALESCE(due_date,'') ASC, id ASC`
	rows, err := s.db.Query(q)
	if err != nil {
		return nil
	}
	defer rows.Close()
	var out []Todo
	for rows.Next() {
		t, err := scanTodo(rows)
		if err != nil {
			continue
		}
		out = append(out, *t)
	}
	return out
}

// ToggleTodo flips the done flag and returns the updated todo (nil if missing).
func (s *Store) ToggleTodo(id int64, actor string) (*Todo, error) {
	t := s.GetTodo(id)
	if t == nil {
		return nil, nil
	}
	if t.Done {
		if _, err := s.db.Exec(`UPDATE todos SET done=0, done_by='', done_at=NULL WHERE id=?`, id); err != nil {
			return nil, err
		}
		t.Done = false
		t.DoneBy = ""
		t.DoneAt = 0
		return t, nil
	}
	now := time.Now().Unix()
	if _, err := s.db.Exec(`UPDATE todos SET done=1, done_by=?, done_at=? WHERE id=?`, actor, now, id); err != nil {
		return nil, err
	}
	t.Done = true
	t.DoneBy = actor
	t.DoneAt = now
	return t, nil
}

// DeleteTodo deletes a todo; creates only by actor unless isAdmin.
func (s *Store) DeleteTodo(id int64, actor string, isAdmin bool) (bool, error) {
	var res sql.Result
	var err error
	if isAdmin {
		res, err = s.db.Exec(`DELETE FROM todos WHERE id=?`, id)
	} else {
		res, err = s.db.Exec(`DELETE FROM todos WHERE id=? AND creator=?`, id, actor)
	}
	if err != nil {
		return false, err
	}
	n, _ := res.RowsAffected()
	return n > 0, nil
}

// MarkTodoNotified stores the notified slot key for a todo.
func (s *Store) MarkTodoNotified(id int64, key string) {
	_, _ = s.db.Exec(`UPDATE todos SET last_notified=? WHERE id=?`, key, id)
}

// ---------- templates ----------

// ListTemplates lists templates newest first.
func (s *Store) ListTemplates() []Template {
	rows, err := s.db.Query(`SELECT id, title, content, created_by, created_at FROM templates ORDER BY id ASC`)
	if err != nil {
		return nil
	}
	defer rows.Close()
	var out []Template
	for rows.Next() {
		var t Template
		if err := rows.Scan(&t.ID, &t.Title, &t.Content, &t.CreatedBy, &t.CreatedAt); err != nil {
			continue
		}
		out = append(out, t)
	}
	return out
}

// AddTemplate inserts a template.
func (s *Store) AddTemplate(title, content, createdBy string) (int64, error) {
	res, err := s.db.Exec(`INSERT INTO templates(title, content, created_by, created_at) VALUES(?,?,?,?)`, title, content, createdBy, time.Now().Unix())
	if err != nil {
		return 0, err
	}
	return res.LastInsertId()
}

// DeleteTemplate deletes a template; only the creator unless isAdmin.
func (s *Store) DeleteTemplate(id int64, actor string, isAdmin bool) (bool, error) {
	var res sql.Result
	var err error
	if isAdmin {
		res, err = s.db.Exec(`DELETE FROM templates WHERE id=?`, id)
	} else {
		res, err = s.db.Exec(`DELETE FROM templates WHERE id=? AND created_by=?`, id, actor)
	}
	if err != nil {
		return false, err
	}
	n, _ := res.RowsAffected()
	return n > 0, nil
}

// ---------- anniversaries ----------

const annivCols = `id, title, date, kind, note, creator, created_at, calendar_type, lunar_year, lunar_month, lunar_day, is_leap, remind_time, remind_enabled, last_notified`

func scanAnniversary(sc interface{ Scan(...any) error }) (*Anniversary, error) {
	var a Anniversary
	var note, calType, lastNotified sql.NullString
	var lunarYear, lunarMonth, lunarDay, isLeap, remindEnabled sql.NullInt64
	if err := sc.Scan(&a.ID, &a.Title, &a.Date, &a.Kind, &note, &a.Creator, &a.CreatedAt, &calType,
		&lunarYear, &lunarMonth, &lunarDay, &isLeap, &a.RemindTime, &remindEnabled, &lastNotified); err != nil {
		return nil, err
	}
	a.Note = note.String
	a.CalendarType = calType.String
	if a.CalendarType == "" {
		a.CalendarType = "solar"
	}
	a.LunarYear = int(lunarYear.Int64)
	a.LunarMonth = int(lunarMonth.Int64)
	a.LunarDay = int(lunarDay.Int64)
	a.IsLeap = isLeap.Int64 == 1
	if a.RemindTime == "" {
		a.RemindTime = "09:00"
	}
	if remindEnabled.Valid {
		a.RemindEnabled = remindEnabled.Int64 == 1
	} else {
		a.RemindEnabled = true
	}
	a.LastNotified = lastNotified.String
	return &a, nil
}

// AddAnniversary inserts an anniversary.
func (s *Store) AddAnniversary(p AddAnniversaryParams) (int64, error) {
	if p.CalendarType == "" {
		p.CalendarType = "solar"
	}
	if p.Kind == "" {
		p.Kind = "anniversary"
	}
	if p.RemindTime == "" {
		p.RemindTime = "09:00"
	}
	var ly, lm, ld any
	if p.CalendarType == "lunar" {
		ly, lm, ld = p.LunarYear, p.LunarMonth, p.LunarDay
	}
	res, err := s.db.Exec(`INSERT INTO anniversaries(title, date, kind, note, creator, created_at, calendar_type, lunar_year, lunar_month, lunar_day, is_leap, remind_time, remind_enabled)
		VALUES(?,?,?,?,?,?,?,?,?,?,?,?,?)`,
		p.Title, p.Date, p.Kind, p.Note, p.Creator, time.Now().Unix(), p.CalendarType, ly, lm, ld, boolInt(p.IsLeap), p.RemindTime, boolInt(p.RemindEnabled))
	if err != nil {
		return 0, err
	}
	return res.LastInsertId()
}

// GetAnniversary fetches one anniversary.
func (s *Store) GetAnniversary(id int64) *Anniversary {
	a, err := scanAnniversary(s.db.QueryRow(`SELECT `+annivCols+` FROM anniversaries WHERE id=?`, id))
	if err != nil {
		return nil
	}
	return a
}

// ListAnniversaries lists anniversaries; creator empty means all.
func (s *Store) ListAnniversaries(creator string) []Anniversary {
	var rows *sql.Rows
	var err error
	if creator != "" {
		rows, err = s.db.Query(`SELECT `+annivCols+` FROM anniversaries WHERE creator=? ORDER BY id ASC`, creator)
	} else {
		rows, err = s.db.Query(`SELECT ` + annivCols + ` FROM anniversaries ORDER BY id ASC`)
	}
	if err != nil {
		return nil
	}
	defer rows.Close()
	var out []Anniversary
	for rows.Next() {
		a, err := scanAnniversary(rows)
		if err != nil {
			continue
		}
		out = append(out, *a)
	}
	return out
}

// DeleteAnniversary deletes an anniversary; only creator unless isAdmin.
func (s *Store) DeleteAnniversary(id int64, actor string, isAdmin bool) (bool, error) {
	var res sql.Result
	var err error
	if isAdmin {
		res, err = s.db.Exec(`DELETE FROM anniversaries WHERE id=?`, id)
	} else {
		res, err = s.db.Exec(`DELETE FROM anniversaries WHERE id=? AND creator=?`, id, actor)
	}
	if err != nil {
		return false, err
	}
	n, _ := res.RowsAffected()
	return n > 0, nil
}

// MarkAnniversaryNotified records the last notified date string.
func (s *Store) MarkAnniversaryNotified(id int64, day string) {
	_, _ = s.db.Exec(`UPDATE anniversaries SET last_notified=? WHERE id=?`, day, id)
}

// ---------- audit logs ----------

// AddLog appends an audit log entry (detail truncated to 500 characters).
func (s *Store) AddLog(actor, action, detail string) {
	r := []rune(detail)
	if len(r) > 500 {
		detail = string(r[:500])
	}
	_, _ = s.db.Exec(`INSERT INTO audit_logs(ts, actor, action, detail) VALUES(?,?,?,?)`, time.Now().Unix(), actor, action, detail)
}

// ListLogs lists recent audit logs, newest first.
func (s *Store) ListLogs(limit int) []AuditLog {
	rows, err := s.db.Query(`SELECT id, ts, actor, action, detail FROM audit_logs ORDER BY id DESC LIMIT ?`, limit)
	if err != nil {
		return nil
	}
	defer rows.Close()
	var out []AuditLog
	for rows.Next() {
		var l AuditLog
		var detail sql.NullString
		if err := rows.Scan(&l.ID, &l.TS, &l.Actor, &l.Action, &detail); err != nil {
			continue
		}
		l.Detail = detail.String
		out = append(out, l)
	}
	return out
}
