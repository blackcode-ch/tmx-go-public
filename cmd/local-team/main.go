package main

import (
	"context"
	"flag"
	"fmt"
	"log"
	"os"
	"os/signal"
	"path/filepath"
	"time"

	"github.com/blackcode-ch/tmx-go/internal/localteam"
)

func main() {
	var opt localteam.Options
	flag.StringVar(&opt.Workspace, "work", "", "prepared shared job directory containing task.md")
	flag.StringVar(&opt.State, "state", "", "new directory for the isolated tmx state")
	flag.StringVar(&opt.Endpoint, "endpoint", "", "override TMXG_LOCAL_BASE_URL for this run")
	flag.StringVar(&opt.Model, "model", "", "model's wire name")
	flag.DurationVar(&opt.Budget, "budget", 15*time.Minute, "team wall-time budget")
	flag.IntVar(&opt.MaxTokens, "max-tokens", 1024, "maximum output tokens per model request")
	flag.BoolVar(&opt.OllamaTimings, "ollama-timings", false, "use Ollama native chat API to collect prompt and decode timings")
	flag.BoolVar(&opt.FitSmoke, "fit-smoke", false, "exercise all five model slots with independent native mail and tool calls")
	flag.Parse()
	if err := run(opt); err != nil {
		log.Fatal(err)
	}
}

func run(opt localteam.Options) error {
	if opt.Workspace == "" || opt.State == "" {
		return fmt.Errorf("-work and -state are required")
	}
	var err error
	opt.Workspace, err = filepath.Abs(opt.Workspace)
	if err != nil {
		return err
	}
	opt.State, err = filepath.Abs(opt.State)
	if err != nil {
		return err
	}
	if rel, err := filepath.Rel(opt.Workspace, opt.State); err == nil && filepath.IsLocal(rel) {
		return fmt.Errorf("isolated tmx state must be outside the shared folder")
	}
	if err := os.Mkdir(opt.State, 0700); err != nil {
		return fmt.Errorf("create isolated tmx state: %w", err)
	}
	ctx, cancel := signal.NotifyContext(context.Background(), os.Interrupt)
	defer cancel()
	result, err := localteam.Run(ctx, opt)
	if err != nil {
		return err
	}
	fmt.Printf("%s (%d rounds, %.2fs)\n", result.Stop, result.Rounds, result.WallSeconds)
	if !result.Success {
		return fmt.Errorf("team stopped before completion")
	}
	return nil
}
