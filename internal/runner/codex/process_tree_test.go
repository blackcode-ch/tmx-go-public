package codex

import (
	"context"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"testing"
	"time"

	"github.com/blackcode-ch/tmx-go/internal/runner"
	"github.com/blackcode-ch/tmx-go/internal/sysinfo"
)

// Both descendants inherit the writer. The leader exits while another process
// still holds it, reproducing the Windows pipe that outlived the Codex PID.
func TestCodexTreeHelper(t *testing.T) {
	switch os.Getenv("TMX_CODEX_TREE_ROLE") {
	case "holder":
		time.Sleep(time.Minute)
		os.Exit(0)
	case "leader":
		child := exec.Command(os.Args[0], "-test.run=^TestCodexTreeHelper$")
		child.Env = append(os.Environ(), "TMX_CODEX_TREE_ROLE=holder")
		child.Stdout = os.Stdout
		if err := child.Start(); err != nil {
			os.Exit(2)
		}
		if os.WriteFile(os.Getenv("TMX_CODEX_TREE_PID"), []byte(strconv.Itoa(child.Process.Pid)), 0600) != nil {
			os.Exit(3)
		}
		_, _ = io.Copy(io.Discard, os.Stdin)
		os.Exit(0)
	}
}

func TestCodexReapsPipeHoldingDescendantAfterLeaderDies(t *testing.T) {
	pidfile := filepath.Join(t.TempDir(), "holder")
	cmd := exec.Command(os.Args[0], "-test.run=^TestCodexTreeHelper$")
	cmd.Env = append(os.Environ(), "TMX_CODEX_TREE_ROLE=leader", "TMX_CODEX_TREE_PID="+pidfile)
	setProcAttr(cmd)
	input, err := cmd.StdinPipe()
	if err != nil {
		t.Fatal(err)
	}
	rd, wr, err := os.Pipe()
	if err != nil {
		t.Fatal(err)
	}
	defer rd.Close()
	defer wr.Close()
	cmd.Stdout = wr
	if err = cmd.Start(); err != nil {
		t.Fatal(err)
	}
	cleanup, err := ownGroup(cmd)
	if err != nil {
		_ = cmd.Process.Kill()
		_ = cmd.Wait()
		t.Fatal(err)
	}
	wr.Close()
	p := &process{parser: &parser{}, cmd: cmd, stdin: input, reapGroup: cleanup, events: make(chan runner.Event, 16), stderr: &tailBuffer{max: stderrTail}, done: make(chan struct{})}
	go p.run(rd)
	t.Cleanup(func() {
		_ = cmd.Process.Kill()
		ctx, cancel := context.WithTimeout(context.Background(), time.Second)
		defer cancel()
		_ = p.Stop(ctx)
	})
	var holder int
	for until := time.Now().Add(5 * time.Second); holder == 0 && time.Now().Before(until); {
		raw, _ := os.ReadFile(pidfile)
		holder, _ = strconv.Atoi(string(raw))
		time.Sleep(10 * time.Millisecond)
	}
	if holder == 0 {
		t.Fatal("descendant did not start")
	}
	birth := sysinfo.ProcessStart(holder)
	if err = cmd.Process.Kill(); err != nil {
		t.Fatal(err)
	}
	select {
	case <-p.done:
	case <-time.After(8 * time.Second):
		t.Fatal("runner wedged on inherited stdout")
	}
	for until := time.Now().Add(3 * time.Second); time.Now().Before(until); {
		if sysinfo.ProcessGone(holder, birth) {
			return
		}
		time.Sleep(10 * time.Millisecond)
	}
	t.Fatalf("descendant PID %d survived", holder)
}
