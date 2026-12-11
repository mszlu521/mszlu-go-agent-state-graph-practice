package main

import (
	"database/sql"
	_ "embed"
	"errors"
	"fmt"
	"strings"
	"time"

	_ "modernc.org/sqlite"
)

//go:embed schema.sql
var schemaSQL string

const (
	StateReceived      = "RECEIVED"
	StateClassified    = "CLASSIFIED"
	StateEvidenceReady = "EVIDENCE_READY"
	StateWaitingReview = "WAITING_REVIEW"
	StateDone          = "DONE"
	StateRejected      = "REJECTED"
)

var validStates = map[string]bool{StateReceived: true, StateClassified: true, StateEvidenceReady: true, StateWaitingReview: true, StateDone: true, StateRejected: true}

func isValidState(state string) bool { return validStates[state] }

func canTransition(from, to string) bool {
	if !isValidState(from) || !isValidState(to) {
		return false
	}
	switch from {
	case StateReceived:
		return to == StateClassified
	case StateClassified:
		return to == StateEvidenceReady
	case StateEvidenceReady:
		return to == StateWaitingReview
	case StateWaitingReview:
		return to == StateDone || to == StateRejected
	default:
		return false
	}
}

type GraphError struct{ Code, Message string }

func (e *GraphError) Error() string {
	if e.Message == "" {
		return e.Code
	}
	return e.Code + ": " + e.Message
}
func graphError(code string) error { return &GraphError{Code: code} }

type EventView struct {
	Actor, Type, FromState, ToState string
	Version                         int
	Detail                          string
	ID, CreatedAt                   int64
}
type ThreadView struct {
	ThreadID, Owner, Subject, State string
	Version                         int
	Category, PolicyID, Draft       string
	Events                          []EventView
}
type StateGraphStore struct{ db *sql.DB }

func OpenStateGraphStore(path string) (*StateGraphStore, error) {
	db, err := sql.Open("sqlite", path)
	if err != nil {
		return nil, fmt.Errorf("open sqlite checkpoint: %w", err)
	}
	db.SetMaxOpenConns(1)
	db.SetMaxIdleConns(1)
	if _, err = db.Exec("PRAGMA foreign_keys=ON; PRAGMA busy_timeout=3000;"); err != nil {
		_ = db.Close()
		return nil, err
	}
	if _, err = db.Exec(schemaSQL); err != nil {
		_ = db.Close()
		return nil, fmt.Errorf("initialize schema: %w", err)
	}
	return &StateGraphStore{db: db}, nil
}
func (s *StateGraphStore) Close() error { return s.db.Close() }

func bounded(value, name string, max int) (string, error) {
	value = strings.TrimSpace(value)
	if value == "" || len(value) > max {
		return "", &GraphError{Code: "INVALID_INPUT", Message: name + " is required and bounded"}
	}
	return value, nil
}
func classify(subject, body string) string {
	value := strings.ToLower(subject + " " + body)
	if strings.Contains(value, "物流") || strings.Contains(value, "配送") || strings.Contains(value, "shipping") {
		return "shipping"
	}
	if strings.ContainsAny(value, "退款支付发票账单") || strings.Contains(value, "refund") || strings.Contains(value, "billing") {
		return "billing"
	}
	if strings.ContainsAny(value, "登录账号密码权限") || strings.Contains(value, "account") || strings.Contains(value, "login") {
		return "account"
	}
	if strings.ContainsAny(value, "设备硬件") || strings.Contains(value, "device") {
		return "device"
	}
	return "access"
}
func policyFor(category string) (string, string) {
	switch category {
	case "billing":
		return "billing-v3", "只准备订单核验建议，不执行退款或支付。"
	case "account":
		return "account-v1", "按获批流程核验身份，不索取密码或验证码。"
	case "shipping":
		return "shipping-v1", "只核对配送进度和非敏感物流编号，不承诺具体送达时间。"
	case "device":
		return "device-v1", "核对客户端版本、设备型号和可复现步骤，不收集设备口令或个人文件。"
	default:
		return "access-v2", "核对课程地址、时间和非敏感错误编号。"
	}
}

func (s *StateGraphStore) Start(threadID, owner, subject, body string) (ThreadView, error) {
	return s.startWithTool(threadID, owner, subject, body, "lookupPolicy")
}

func (s *StateGraphStore) startWithTool(threadID, owner, subject, body, tool string) (ThreadView, error) {
	var err error
	if threadID, err = bounded(threadID, "threadId", 100); err != nil {
		return ThreadView{}, err
	}
	if owner, err = bounded(owner, "owner", 80); err != nil {
		return ThreadView{}, err
	}
	if owner != "learner-a" && owner != "learner-b" {
		return ThreadView{}, graphError("UNAUTHORIZED")
	}
	if subject, err = bounded(subject, "subject", 240); err != nil {
		return ThreadView{}, err
	}
	if body, err = bounded(body, "body", 4000); err != nil {
		return ThreadView{}, err
	}
	tx, err := s.db.Begin()
	if err != nil {
		return ThreadView{}, err
	}
	defer func() { _ = tx.Rollback() }()
	var exists string
	scanErr := tx.QueryRow("SELECT thread_id FROM graph_threads WHERE thread_id=?", threadID).Scan(&exists)
	if scanErr == nil {
		return ThreadView{}, graphError("THREAD_EXISTS")
	}
	if !errors.Is(scanErr, sql.ErrNoRows) {
		return ThreadView{}, scanErr
	}
	now := time.Now().UnixMilli()
	if _, err = tx.Exec("INSERT INTO graph_threads(thread_id,owner_id,subject,body,state,version,created_at,updated_at) VALUES(?,?,?,?,?,?,?,?)", threadID, owner, subject, body, StateReceived, 1, now, now); err != nil {
		return ThreadView{}, err
	}
	if err = insertEvent(tx, threadID, threadID+":received", owner, "GRAPH_STARTED", "", StateReceived, 1, "input accepted", now); err != nil {
		return ThreadView{}, err
	}
	category := classify(subject, body)
	if _, err = tx.Exec("UPDATE graph_threads SET category=?,state=?,version=?,updated_at=? WHERE thread_id=? AND version=?", category, StateClassified, 2, now, threadID, 1); err != nil {
		return ThreadView{}, err
	}
	if err = insertEvent(tx, threadID, threadID+":classified", "graph", "CLASSIFIED", StateReceived, StateClassified, 2, "category="+category, now); err != nil {
		return ThreadView{}, err
	}
	if !allowedTool(tool) {
		return ThreadView{}, graphError("UNKNOWN_TOOL")
	}
	policyID, policyText := policyFor(category)
	if _, err = tx.Exec("UPDATE graph_threads SET policy_id=?,policy_text=?,state=?,version=?,updated_at=? WHERE thread_id=? AND version=?", policyID, policyText, StateEvidenceReady, 3, now, threadID, 2); err != nil {
		return ThreadView{}, err
	}
	if err = insertEvent(tx, threadID, threadID+":evidence", "graph", "POLICY_RETRIEVED", StateClassified, StateEvidenceReady, 3, "policy="+policyID, now); err != nil {
		return ThreadView{}, err
	}
	if _, err = tx.Exec("UPDATE graph_threads SET draft=?,state=?,version=?,updated_at=? WHERE thread_id=? AND version=?", "建议回复："+policyText, StateWaitingReview, 4, now, threadID, 3); err != nil {
		return ThreadView{}, err
	}
	if err = insertEvent(tx, threadID, threadID+":waiting-review", "graph", "WAITING_REVIEW", StateEvidenceReady, StateWaitingReview, 4, "approval required", now); err != nil {
		return ThreadView{}, err
	}
	if err = tx.Commit(); err != nil {
		return ThreadView{}, err
	}
	err = nil
	return s.Get(threadID, owner)
}

func allowedTool(tool string) bool { return tool == "lookupPolicy" }

func (s *StateGraphStore) Resume(threadID, operator, decision string, expectedVersion int, eventKey string) (ThreadView, error) {
	var err error
	if threadID, err = bounded(threadID, "threadId", 100); err != nil {
		return ThreadView{}, err
	}
	if operator, err = bounded(operator, "operator", 80); err != nil {
		return ThreadView{}, err
	}
	if eventKey, err = bounded(eventKey, "eventKey", 160); err != nil {
		return ThreadView{}, err
	}
	if (decision != "approve" && decision != "reject") || expectedVersion < 1 {
		return ThreadView{}, graphError("INVALID_DECISION")
	}
	tx, err := s.db.Begin()
	if err != nil {
		return ThreadView{}, err
	}
	defer func() { _ = tx.Rollback() }()
	eventType := "HUMAN_" + strings.ToUpper(decision)
	var priorThread, priorActor, priorType string
	var priorVersion int
	rowErr := tx.QueryRow("SELECT thread_id,actor_id,event_type,version FROM graph_events WHERE event_key=?", eventKey).Scan(&priorThread, &priorActor, &priorType, &priorVersion)
	if rowErr == nil {
		if priorThread != threadID || priorActor != operator || priorType != eventType || priorVersion != expectedVersion+1 {
			return ThreadView{}, graphError("IDEMPOTENCY_CONFLICT")
		}
		if err = tx.Commit(); err != nil {
			return ThreadView{}, err
		}
		err = nil
		return s.Get(threadID, operator)
	}
	if !errors.Is(rowErr, sql.ErrNoRows) {
		return ThreadView{}, rowErr
	}
	if operator != "operator-01" {
		return ThreadView{}, graphError("OPERATOR_REQUIRED")
	}
	var state string
	var version int
	scanErr := tx.QueryRow("SELECT state,version FROM graph_threads WHERE thread_id=?", threadID).Scan(&state, &version)
	if errors.Is(scanErr, sql.ErrNoRows) {
		return ThreadView{}, graphError("NOT_FOUND")
	}
	if scanErr != nil {
		return ThreadView{}, scanErr
	}
	if !validStates[state] || state != StateWaitingReview {
		return ThreadView{}, graphError("INVALID_STATE")
	}
	if version != expectedVersion {
		return ThreadView{}, graphError("STALE_VERSION")
	}
	next := StateDone
	if decision == "reject" {
		next = StateRejected
	}
	if !canTransition(state, next) {
		return ThreadView{}, graphError("INVALID_TRANSITION")
	}
	result, err := tx.Exec("UPDATE graph_threads SET state=?,version=?,updated_at=? WHERE thread_id=? AND state=? AND version=?", next, expectedVersion+1, time.Now().UnixMilli(), threadID, StateWaitingReview, expectedVersion)
	if err != nil {
		return ThreadView{}, err
	}
	changed, err := result.RowsAffected()
	if err != nil {
		return ThreadView{}, err
	}
	if changed != 1 {
		return ThreadView{}, graphError("STATE_CONFLICT")
	}
	if err = insertEvent(tx, threadID, eventKey, operator, eventType, StateWaitingReview, next, expectedVersion+1, "human decision", time.Now().UnixMilli()); err != nil {
		return ThreadView{}, err
	}
	if err = tx.Commit(); err != nil {
		return ThreadView{}, err
	}
	err = nil
	return s.Get(threadID, operator)
}

func insertEvent(tx *sql.Tx, threadID, key, actor, typ, from, to string, version int, detail string, now int64) error {
	_, err := tx.Exec("INSERT INTO graph_events(thread_id,event_key,actor_id,event_type,from_state,to_state,version,detail,created_at) VALUES(?,?,?,?,?,?,?,?,?)", threadID, key, actor, typ, from, to, version, detail, now)
	return err
}
func (s *StateGraphStore) Get(threadID, viewer string) (ThreadView, error) {
	threadID = strings.TrimSpace(threadID)
	if viewer != "learner-a" && viewer != "learner-b" && viewer != "operator-01" {
		return ThreadView{}, graphError("UNAUTHORIZED")
	}
	var view ThreadView
	var body, policyText string
	err := s.db.QueryRow("SELECT thread_id,owner_id,subject,body,state,version,category,policy_id,policy_text,draft FROM graph_threads WHERE thread_id=?", threadID).Scan(&view.ThreadID, &view.Owner, &view.Subject, &body, &view.State, &view.Version, &view.Category, &view.PolicyID, &policyText, &view.Draft)
	if errors.Is(err, sql.ErrNoRows) {
		return ThreadView{}, graphError("NOT_FOUND")
	}
	if err != nil {
		return ThreadView{}, err
	}
	if strings.HasPrefix(viewer, "learner") && view.Owner != viewer {
		return ThreadView{}, graphError("OWNER_MISMATCH")
	}
	if !isValidState(view.State) {
		return ThreadView{}, graphError("INVALID_STATE")
	}
	rows, err := s.db.Query("SELECT id,actor_id,event_type,from_state,to_state,version,detail,created_at FROM graph_events WHERE thread_id=? ORDER BY id", threadID)
	if err != nil {
		return ThreadView{}, err
	}
	defer rows.Close()
	for rows.Next() {
		var event EventView
		if err = rows.Scan(&event.ID, &event.Actor, &event.Type, &event.FromState, &event.ToState, &event.Version, &event.Detail, &event.CreatedAt); err != nil {
			return ThreadView{}, err
		}
		view.Events = append(view.Events, event)
	}
	if err = rows.Err(); err != nil {
		return ThreadView{}, err
	}
	return view, nil
}
