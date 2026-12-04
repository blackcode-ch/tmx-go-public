package fleet

import (
	"bytes"
	"context"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"sync/atomic"
	"testing"
	"time"

	"github.com/blackcode-ch/tmx-go/internal/config"
	"github.com/blackcode-ch/tmx-go/internal/hiddenexec"
	"github.com/blackcode-ch/tmx-go/internal/model"
	"github.com/blackcode-ch/tmx-go/internal/runner"
	"github.com/blackcode-ch/tmx-go/internal/runner/fake"
	"github.com/blackcode-ch/tmx-go/internal/runner/local"
	"github.com/blackcode-ch/tmx-go/internal/store"
)

func TestLocalHarnessRestartDrill(t *testing.T) {
	if stage := os.Getenv("TMX_LOCAL_DRILL_STAGE"); stage != "" {
		runLocalDrillChild(t, stage)
		return
	}
	var restarted atomic.Bool
	afterMail := make(chan struct{}, 1)
	server := httptest.NewServer(localAuditModel(t, func(r *http.Request) bool {
		if restarted.Load() {
			return false
		}
		select {
		case afterMail <- struct{}{}:
		default:
		}
		<-r.Context().Done()
		return true
	}))
	defer server.Close()
	home := t.TempDir()
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	start := func(stage string) (*exec.Cmd, *bytes.Buffer) {
		t.Helper()
		cmd := hiddenexec.CommandContext(ctx, os.Args[0], "-test.run=^TestLocalHarnessRestartDrill$")
		cmd.Env = append(os.Environ(), "TMX_LOCAL_DRILL_STAGE="+stage, "TMX_LOCAL_DRILL_HOME="+home, "TMX_LOCAL_DRILL_ENDPOINT="+server.URL+"/v1")
		log := new(bytes.Buffer)
		cmd.Stdout, cmd.Stderr = log, log
		if err := cmd.Start(); err != nil {
			t.Fatal(err)
		}
		return cmd, log
	}
	first, log := start("admit")
	select {
	case <-afterMail:
	case <-ctx.Done():
		_ = first.Wait()
		t.Fatalf("first process never reached its journaled mail result: %s", log)
	}
	if err := first.Process.Kill(); err != nil {
		t.Fatal(err)
	}
	if err := first.Wait(); err == nil {
		t.Fatal("expected abrupt process termination")
	}
	restarted.Store(true)
	second, log := start("recover")
	if err := second.Wait(); err != nil {
		t.Fatalf("recovery process: %v\n%s", err, log)
	}

	db, err := store.Open((config.Paths{Home: home}).DB())
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	agents, err := db.ListAgents()
	if err != nil {
		t.Fatal(err)
	}
	var seat model.Agent
	for _, a := range agents {
		if a.Name == "restart-audit" {
			seat = a
		}
	}
	msgs, err := db.ListMessages(store.MessageFilter{From: seat.ID})
	if err != nil || len(msgs) != 1 || msgs[0].ReplyTo == "" || msgs[0].Body != "Receipt: receipt.md" {
		t.Fatalf("expected exactly one receipt reply: %v, %v", msgs, err)
	}
	events, err := db.RecoveryRecords(seat.ID, 0, 100)
	if err != nil {
		t.Fatal(err)
	}
	var admission, result *store.RecoveryEnvelope
	for _, row := range events {
		event := row.Envelope
		if row.Rejection != "" || event.DeliveryID != msgs[0].ReplyTo {
			continue
		}
		switch event.Kind {
		case runner.EvInputAccepted:
			if admission != nil {
				t.Fatal("duplicate durable admission")
			}
			admission = &event
		case runner.EvResult:
			if result != nil {
				t.Fatal("duplicate durable result")
			}
			result = &event
		}
	}
	if admission == nil || result == nil || admission.Detail.ReceiptID == "" ||
		result.Detail.ReceiptID != admission.Detail.ReceiptID || result.TurnID != admission.TurnID ||
		result.ProcessGeneration == admission.ProcessGeneration || result.Detail.Status != runner.TurnCompleted {
		t.Fatalf("expected a correlated result across generations: admission=%+v result=%+v", admission, result)
	}
	threads, err := db.ListThreads()
	if err != nil {
		t.Fatal(err)
	}
	notes := 0
	for _, thread := range threads {
		entries, err := db.Entries(thread.ID)
		if err != nil {
			t.Fatal(err)
		}
		for _, e := range entries {
			if e.ByID == seat.ID && e.Text == "Audit filed in receipt.md" {
				notes++
			}
		}
	}
	if notes != 1 {
		t.Fatalf("Matrix results: %d", notes)
	}
	receipt, err := os.ReadFile(filepath.Join(seat.Cwd, "receipt.md"))
	if err != nil || string(receipt) != "Audit done" {
		t.Fatalf("receipt=%q error=%v", receipt, err)
	}
	files, err := os.ReadDir(seat.Cwd)
	if err != nil {
		t.Fatal(err)
	}
	if len(files) != 1 || files[0].Name() != "receipt.md" {
		t.Fatalf("unexpected project files: %v", files)
	}
}

func runLocalDrillChild(t *testing.T, stage string) {
	t.Helper()
	home := os.Getenv("TMX_LOCAL_DRILL_HOME")
	t.Setenv(config.EnvHome, home)
	paths := config.Paths{Home: home}
	if err := paths.Ensure(); err != nil {
		t.Fatal(err)
	}
	db, err := store.Open(paths.DB())
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { db.Close() })
	e := &env{t: t, home: home, workspace: filepath.Join(home, "projects"), st: db, chat: fake.New(), term: fake.New()}
	e.chatRunner = runner.ByHarness{
		model.HarnessClaude: e.chat,
		model.HarnessLocal:  &local.Runner{JournalDir: filepath.Join(home, "local-harness"), BaseURL: os.Getenv("TMX_LOCAL_DRILL_ENDPOINT")},
	}
	f := e.started()
	if stage == "admit" {
		project := workerProject(t, f)
		seat, err := f.LaunchAgent(OwnerCaller, LaunchRequest{ProjectID: project, Name: "restart-audit", Harness: model.HarnessLocal, Model: "fake"})
		if err != nil {
			t.Fatal(err)
		}
		if _, err := f.SendMessage(OwnerCaller, SendRequest{To: seat.ID, Body: "audit request"}); err != nil {
			t.Fatal(err)
		}
		// The parent kills this process after the model sees the persisted tool result.
		<-time.After(35 * time.Second)
		t.Fatal("parent did not trigger the crash")
	}
	eventually(t, "resumed native result", func() bool {
		rows, _ := f.Timeline("restart-audit", 0, 100)
		for _, row := range rows {
			if row.Kind == model.EntryAssistant && row.Text == "Finished" {
				return true
			}
		}
		return false
	})
}
