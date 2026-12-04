package cli

import (
	"os"
	"testing"

	"github.com/blackcode-ch/tmx-go/internal/config"
	"github.com/blackcode-ch/tmx-go/internal/model"
	"github.com/blackcode-ch/tmx-go/internal/runner"
	"github.com/blackcode-ch/tmx-go/internal/runner/local"
)

func TestLocalRunnerEndpoint(t *testing.T) {
	paths := config.Paths{Home: t.TempDir()}
	check := func(want string) {
		t.Helper()
		cfg, err := config.Load(paths)
		if err != nil {
			t.Fatal(err)
		}
		got := runners(paths.Home, cfg.EffectiveLocalBaseURL())[model.ModeChat].(runner.ByHarness)[model.HarnessLocal].(*local.Runner).BaseURL
		if got != want {
			t.Fatalf("local runner endpoint = %q, want %q", got, want)
		}
	}
	t.Setenv(config.EnvLocalBaseURL, "")
	check("http://127.0.0.1:11434/v1")
	if err := os.WriteFile(paths.ConfigFile(), []byte(`{"local_base_url":"http://127.0.0.1:11449/v1"}`), 0600); err != nil {
		t.Fatal(err)
	}
	check("http://127.0.0.1:11449/v1")
	t.Setenv(config.EnvLocalBaseURL, "http://127.0.0.1:15849/v1")
	check("http://127.0.0.1:15849/v1")
}

func TestLocalRunnerTerseOutputIsOptIn(t *testing.T) {
	for _, value := range []string{"", "1"} {
		t.Setenv("TMXG_LOCAL_TERSE_OUTPUT", value)
		localRunner := runners(t.TempDir(), "")[model.ModeChat].(runner.ByHarness)[model.HarnessLocal].(*local.Runner)
		if localRunner.TerseOutput != (value == "1") {
			t.Fatalf("terse output = %v with flag %q", localRunner.TerseOutput, value)
		}
	}
}
