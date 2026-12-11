package main

import (
	"errors"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
)

func fixture(t *testing.T) (*StateGraphStore, string) {
	t.Helper()
	path := filepath.Join(t.TempDir(), "graph.sqlite")
	store, err := OpenStateGraphStore(path)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = store.Close() })
	return store, path
}
func code(err error) string {
	var graphErr *GraphError
	if errors.As(err, &graphErr) {
		return graphErr.Code
	}
	return ""
}

func TestStateContractRejectsUnknownState(t *testing.T) {
	cases := []struct {
		name  string
		state string
		want  bool
	}{
		{name: "received", state: StateReceived, want: true},
		{name: "classified", state: StateClassified, want: true},
		{name: "evidence ready", state: StateEvidenceReady, want: true},
		{name: "waiting review", state: StateWaitingReview, want: true},
		{name: "done", state: StateDone, want: true},
		{name: "rejected", state: StateRejected, want: true},
		{name: "misspelled", state: "WAITING_REVEIW", want: false},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if got := isValidState(tc.state); got != tc.want {
				t.Fatalf("isValidState(%q) = %v, want %v", tc.state, got, tc.want)
			}
		})
	}
}

func TestAllowsOnlyDeclaredTransitions(t *testing.T) {
	cases := []struct {
		name, from, to string
		want           bool
	}{
		{"classify", StateReceived, StateClassified, true},
		{"policy", StateClassified, StateEvidenceReady, true},
		{"wait for review", StateEvidenceReady, StateWaitingReview, true},
		{"approve", StateWaitingReview, StateDone, true},
		{"reject", StateWaitingReview, StateRejected, true},
		{"skip review", StateReceived, StateDone, false},
		{"leave terminal state", StateDone, StateWaitingReview, false},
		{"unknown state", "WAITING_REVEIW", StateDone, false},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if got := canTransition(tc.from, tc.to); got != tc.want {
				t.Fatalf("canTransition(%q, %q) = %v, want %v", tc.from, tc.to, got, tc.want)
			}
		})
	}
}

func TestToolAllowlist(t *testing.T) {
	if !allowedTool("lookupPolicy") {
		t.Fatal("read-only policy lookup should be allowed")
	}
	for _, tool := range []string{"refundOrder", "sendMessage", ""} {
		if allowedTool(tool) {
			t.Errorf("tool %q should not be allowed", tool)
		}
	}
}

func TestRunsAllNodesAndPauses(t *testing.T) {
	store, _ := fixture(t)
	row, err := store.Start("t-001", "learner-a", "课程下载故障", "下载返回 503")
	if err != nil {
		t.Fatal(err)
	}
	if row.State != StateWaitingReview || row.Version != 4 || len(row.Events) != 4 || row.PolicyID != "access-v2" {
		t.Fatalf("unexpected view: %+v", row)
	}
	wantTypes := []string{"GRAPH_STARTED", "CLASSIFIED", "POLICY_RETRIEVED", "WAITING_REVIEW"}
	for index, event := range row.Events {
		if event.Type != wantTypes[index] || event.Version != index+1 || event.ID == 0 || event.CreatedAt == 0 {
			t.Fatalf("event %d does not expose ordered audit fields: %+v", index, event)
		}
	}
}
func TestRoutesBillingPolicy(t *testing.T) {
	store, _ := fixture(t)
	row, err := store.Start("t-002", "learner-a", "退款政策", "订单需要核对账单")
	if err != nil {
		t.Fatal(err)
	}
	if row.Category != "billing" || row.PolicyID != "billing-v3" {
		t.Fatalf("unexpected policy: %+v", row)
	}
}
func TestRoutesShippingPolicy(t *testing.T) {
	store, _ := fixture(t)
	row, err := store.Start("t-shipping", "learner-a", "物流状态未更新", "配送信息两天没有变化")
	if err != nil {
		t.Fatal(err)
	}
	if row.Category != "shipping" || row.PolicyID != "shipping-v1" || row.State != StateWaitingReview || len(row.Events) != 4 {
		t.Fatalf("unexpected shipping workflow: %+v", row)
	}
	if row.Events[1].Detail != "category=shipping" || row.Events[2].Detail != "policy=shipping-v1" {
		t.Fatalf("missing routing evidence: %+v", row.Events)
	}
}
func TestRoutesDevicePolicy(t *testing.T) {
	store, _ := fixture(t)
	row, err := store.Start("t-device", "learner-a", "设备无法播放课程", "客户端设备启动后没有声音")
	if err != nil {
		t.Fatal(err)
	}
	if row.Category != "device" || row.PolicyID != "device-v1" || row.State != StateWaitingReview {
		t.Fatalf("unexpected device route: %+v", row)
	}
	if row.Events[1].Detail != "category=device" || row.Events[2].Detail != "policy=device-v1" {
		t.Fatalf("missing device route evidence: %+v", row.Events)
	}
}
func TestRejectsUnknownPersistedState(t *testing.T) {
	store, _ := fixture(t)
	if _, err := store.Start("t-unknown-state", "learner-a", "课程访问异常", "页面报错"); err != nil {
		t.Fatal(err)
	}
	if _, err := store.db.Exec("UPDATE graph_threads SET state=? WHERE thread_id=?", "WAITING_REVEIW", "t-unknown-state"); err != nil {
		t.Fatal(err)
	}
	if _, err := store.Get("t-unknown-state", "learner-a"); code(err) != "INVALID_STATE" {
		t.Fatalf("unknown state code=%s", code(err))
	}
}
func TestRejectsUnknownToolWithoutPartialCheckpoint(t *testing.T) {
	store, _ := fixture(t)
	if _, err := store.startWithTool("t-tool", "learner-a", "课程下载故障", "下载返回 503", "refundOrder"); code(err) != "UNKNOWN_TOOL" {
		t.Fatalf("tool code=%s", code(err))
	}
	if _, err := store.Get("t-tool", "learner-a"); code(err) != "NOT_FOUND" {
		t.Fatalf("failed graph left a checkpoint: %s", code(err))
	}
}
func TestRejectsDuplicateAndInvalidInput(t *testing.T) {
	store, _ := fixture(t)
	if _, err := store.Start("t-003", "learner-a", "访问异常", "页面报错"); err != nil {
		t.Fatal(err)
	}
	if _, err := store.Start("t-003", "learner-a", "其他", "其他"); code(err) != "THREAD_EXISTS" {
		t.Fatalf("duplicate code=%s", code(err))
	}
	if _, err := store.Start("t-004", "learner-a", "", "x"); code(err) != "INVALID_INPUT" {
		t.Fatalf("input code=%s", code(err))
	}
}
func TestEnforcesOwner(t *testing.T) {
	store, _ := fixture(t)
	if _, err := store.Start("t-004", "learner-a", "登录失败", "账号无法登录"); err != nil {
		t.Fatal(err)
	}
	if _, err := store.Get("t-004", "learner-b"); code(err) != "OWNER_MISMATCH" {
		t.Fatalf("owner code=%s", code(err))
	}
	if _, err := store.Get("t-004", "unknown"); code(err) != "UNAUTHORIZED" {
		t.Fatalf("auth code=%s", code(err))
	}
}
func TestApprovesWithVersionAndAudit(t *testing.T) {
	store, _ := fixture(t)
	waiting, _ := store.Start("t-005", "learner-a", "课程访问异常", "页面报错")
	done, err := store.Resume("t-005", "operator-01", "approve", waiting.Version, "event-005")
	if err != nil {
		t.Fatal(err)
	}
	if done.State != StateDone || done.Version != 5 || done.Events[len(done.Events)-1].Type != "HUMAN_APPROVE" {
		t.Fatalf("unexpected done: %+v", done)
	}
}
func TestOwnerBCanReviewAndReplayDecision(t *testing.T) {
	store, _ := fixture(t)
	waiting, err := store.Start("t-owner-b", "learner-b", "课程访问异常", "页面报错")
	if err != nil {
		t.Fatal(err)
	}
	done, err := store.Resume("t-owner-b", "operator-01", "approve", waiting.Version, "event-owner-b")
	if err != nil || done.State != StateDone {
		t.Fatalf("approval failed: row=%+v err=%v", done, err)
	}
	replay, err := store.Resume("t-owner-b", "operator-01", "approve", waiting.Version, "event-owner-b")
	if err != nil || replay.State != StateDone {
		t.Fatalf("idempotent replay failed: row=%+v err=%v", replay, err)
	}
	if _, err := store.Start("t-invalid-owner", "operator-01", "课程访问异常", "页面报错"); code(err) != "UNAUTHORIZED" {
		t.Fatalf("invalid owner code=%s", code(err))
	}
}
func TestRejectsWrongRoleAndStale(t *testing.T) {
	store, _ := fixture(t)
	_, _ = store.Start("t-006", "learner-a", "课程访问异常", "页面报错")
	if _, err := store.Resume("t-006", "learner-a", "approve", 4, "wrong-role"); code(err) != "OPERATOR_REQUIRED" {
		t.Fatalf("role code=%s", code(err))
	}
	if _, err := store.Resume("t-006", "operator-01", "reject", 4, "event-006"); err != nil {
		t.Fatal(err)
	}
	if _, err := store.Resume("t-006", "operator-01", "approve", 4, "event-006b"); code(err) != "INVALID_STATE" && code(err) != "STALE_VERSION" {
		t.Fatalf("stale code=%s", code(err))
	}
}
func TestReopensAndResumesCheckpoint(t *testing.T) {
	store, path := fixture(t)
	if _, err := store.Start("t-007", "learner-a", "课程下载故障", "下载返回 503"); err != nil {
		t.Fatal(err)
	}
	_ = store.Close()
	reopened, err := OpenStateGraphStore(path)
	if err != nil {
		t.Fatal(err)
	}
	defer reopened.Close()
	waiting, err := reopened.Get("t-007", "learner-a")
	if err != nil || waiting.State != StateWaitingReview {
		t.Fatalf("waiting=%+v err=%v", waiting, err)
	}
	done, err := reopened.Resume("t-007", "operator-01", "approve", waiting.Version, "event-007")
	if err != nil || done.State != StateDone {
		t.Fatalf("done=%+v err=%v", done, err)
	}
}

func TestReopensCheckpoint(t *testing.T) {
	store, path := fixture(t)
	if _, err := store.Start("t-reopen", "learner-a", "课程下载故障", "下载返回 503"); err != nil {
		t.Fatal(err)
	}
	if err := store.Close(); err != nil {
		t.Fatal(err)
	}

	reopened, err := OpenStateGraphStore(path)
	if err != nil {
		t.Fatal(err)
	}
	defer reopened.Close()
	waiting, err := reopened.Get("t-reopen", "learner-a")
	if err != nil || waiting.State != StateWaitingReview || waiting.Version != 4 || len(waiting.Events) != 4 {
		t.Fatalf("waiting=%+v err=%v", waiting, err)
	}
}

func TestDecisionEventIsIdempotent(t *testing.T) {
	store, _ := fixture(t)
	_, _ = store.Start("t-008", "learner-a", "课程下载故障", "下载返回 503")
	if _, err := store.Resume("t-008", "operator-01", "approve", 4, "event-008"); err != nil {
		t.Fatal(err)
	}
	if _, err := store.Resume("t-008", "operator-01", "reject", 4, "event-008"); code(err) != "IDEMPOTENCY_CONFLICT" {
		t.Fatalf("idempotency code=%s", code(err))
	}
}
func TestRejectsBadDecisionStaleAndMissing(t *testing.T) {
	store, _ := fixture(t)
	_, _ = store.Start("t-009", "learner-a", "课程下载故障", "下载返回 503")
	if _, err := store.Resume("t-009", "operator-01", "refund", 4, "bad"); code(err) != "INVALID_DECISION" {
		t.Fatalf("decision code=%s", code(err))
	}
	if _, err := store.Resume("t-009", "operator-01", "approve", 3, "stale"); code(err) != "STALE_VERSION" {
		t.Fatalf("version code=%s", code(err))
	}
	if _, err := store.Get("missing", "learner-a"); code(err) != "NOT_FOUND" {
		t.Fatalf("missing code=%s", code(err))
	}
}
func TestResumeRequiresExplicitDecision(t *testing.T) {
	directory := t.TempDir()
	database := filepath.Join(directory, "stategraph.sqlite")
	binary := filepath.Join(directory, "stategraph-cli")
	if runtime.GOOS == "windows" {
		binary += ".exe"
	}
	if output, err := exec.Command("go", "build", "-mod=readonly", "-o", binary, ".").CombinedOutput(); err != nil {
		t.Fatalf("build CLI: %v\n%s", err, output)
	}
	run := func(args ...string) (string, error) {
		output, err := exec.Command(binary, args...).CombinedOutput()
		return string(output), err
	}
	if output, err := run("start", "--db", database, "--thread", "missing-decision", "--owner", "learner-a"); err != nil || !strings.Contains(output, "state=WAITING_REVIEW") {
		t.Fatalf("start output=%q err=%v", output, err)
	}
	output, err := run("resume", "--db", database, "--thread", "missing-decision", "--owner", "operator-01")
	if err == nil || !strings.Contains(output, "INVALID_DECISION") {
		t.Fatalf("missing decision output=%q err=%v", output, err)
	}
	output, err = run("show", "--db", database, "--thread", "missing-decision", "--owner", "learner-a")
	if err != nil || !strings.Contains(output, "state=WAITING_REVIEW") || !strings.Contains(output, "events=4") {
		t.Fatalf("omitted decision changed state: output=%q err=%v", output, err)
	}
}

func TestCLIRejectsBadDecisionAndPreservesPendingReview(t *testing.T) {
	directory := t.TempDir()
	database := filepath.Join(directory, "stategraph.sqlite")
	binary := filepath.Join(directory, "stategraph-cli")
	if runtime.GOOS == "windows" {
		binary += ".exe"
	}
	build := exec.Command("go", "build", "-mod=readonly", "-o", binary, ".")
	if output, err := build.CombinedOutput(); err != nil {
		t.Fatalf("build CLI: %v\n%s", err, output)
	}
	run := func(args ...string) (string, error) {
		command := exec.Command(binary, args...)
		output, err := command.CombinedOutput()
		return string(output), err
	}
	events := func(output string) string {
		for _, field := range strings.Fields(output) {
			if strings.HasPrefix(field, "events=") {
				return field
			}
		}
		return ""
	}
	started, err := run("start", "--db", database, "--thread", "cli-retry", "--owner", "learner-a")
	if err != nil || !strings.Contains(started, "state=WAITING_REVIEW") || !strings.Contains(started, "type=POLICY_RETRIEVED") {
		t.Fatalf("start output=%q err=%v", started, err)
	}
	invalid, err := run("resume", "--db", database, "--thread", "cli-retry", "--owner", "operator-01", "--decision", "refund", "--version", "4")
	if err == nil || !strings.Contains(invalid, "INVALID_DECISION") {
		t.Fatalf("invalid decision output=%q err=%v", invalid, err)
	}
	pending, err := run("show", "--db", database, "--thread", "cli-retry", "--owner", "learner-a")
	if err != nil || !strings.Contains(pending, "state=WAITING_REVIEW") {
		t.Fatalf("invalid input changed the workflow: output=%q err=%v", pending, err)
	}
	if events(started) == "" || events(started) != events(pending) {
		t.Fatalf("invalid input appended an event: started=%q pending=%q", started, pending)
	}
	stale, err := run("resume", "--db", database, "--thread", "cli-retry", "--owner", "operator-01", "--decision", "approve", "--version", "3")
	if err == nil || !strings.Contains(stale, "STALE_VERSION") {
		t.Fatalf("stale decision output=%q err=%v", stale, err)
	}
	stillPending, err := run("show", "--db", database, "--thread", "cli-retry", "--owner", "learner-a")
	if err != nil || !strings.Contains(stillPending, "state=WAITING_REVIEW") || events(started) != events(stillPending) {
		t.Fatalf("stale input changed the workflow: output=%q err=%v", stillPending, err)
	}
	approved, err := run("resume", "--db", database, "--thread", "cli-retry", "--owner", "operator-01", "--decision", "approve", "--version", "4")
	if err != nil || !strings.Contains(approved, "state=DONE") {
		t.Fatalf("valid retry output=%q err=%v", approved, err)
	}
}

func TestFailedCheckpointWriteRollsBackThreadAndEvents(t *testing.T) {
	store, _ := fixture(t)
	if _, err := store.db.Exec(`CREATE TRIGGER reject_evidence_checkpoint
BEFORE UPDATE OF state ON graph_threads
WHEN NEW.state = 'EVIDENCE_READY'
BEGIN SELECT RAISE(ABORT, 'injected checkpoint write failure'); END;`); err != nil {
		t.Fatal(err)
	}
	if _, err := store.Start("t-injected-failure", "learner-a", "课程下载故障", "下载返回 503"); err == nil {
		t.Fatal("expected injected write failure")
	}
	for _, table := range []string{"graph_threads", "graph_events"} {
		var count int
		if err := store.db.QueryRow("SELECT COUNT(*) FROM "+table+" WHERE thread_id=?", "t-injected-failure").Scan(&count); err != nil {
			t.Fatal(err)
		}
		if count != 0 {
			t.Fatalf("rollback left %d rows in %s", count, table)
		}
	}
}
