//go:build !js

// alma-delivery is the per-OS-user background delivery worker spawned solely by
// server-go (when explicitly opted in) via private inherited stdin/stdout using
// the --stdio-v1 line-delimited JSON contract. It NEVER opens a public port and
// NEVER writes protocol frames to stderr.
package main

import (
	"context"
	"encoding/json"
	"flag"
	"fmt"
	"io"
	"os"
	"os/signal"
	"path/filepath"
	"runtime"
	"strings"
	"syscall"

	"github.com/yetone/alma/desktop-native/internal/delivery"
)

var buildVersion = "dev"

func defaultDataDir() string {
	if v := strings.TrimSpace(os.Getenv("ALMA_DATA_DIR")); v != "" {
		return v
	}
	cfgDir, err := os.UserConfigDir()
	if err == nil && cfgDir != "" {
		if runtime.GOOS == "windows" {
			return filepath.Join(cfgDir, "alma")
		}
		return filepath.Join(cfgDir, "alma")
	}
	home, _ := os.UserHomeDir()
	return filepath.Join(home, ".alma")
}

func run(args []string, stdin io.Reader, stdout, stderr io.Writer) int {
	fs := flag.NewFlagSet("alma-delivery", flag.ContinueOnError)
	fs.SetOutput(stderr)
	stdioV1 := fs.Bool("stdio-v1", false, "run private inherited stdin/stdout JSON v1 control protocol")
	dataDir := fs.String("data-dir", defaultDataDir(), "isolated per-user data directory")
	lockDir := fs.String("lock-dir", "", "directory for per-(userRef,profileRef) exclusive worker lock")
	expectUser := fs.String("expect-user-ref", strings.TrimSpace(os.Getenv("ALMA_DELIVERY_USER_REF")), "optional expected hello userRef")
	expectProfile := fs.String("expect-profile-ref", strings.TrimSpace(os.Getenv("ALMA_DELIVERY_PROFILE_REF")), "optional expected hello profileRef")
	showVersion := fs.Bool("version", false, "print build version and exit")

	if err := fs.Parse(args); err != nil {
		return 2
	}
	if *showVersion {
		_, _ = fmt.Fprintln(stdout, buildVersion)
		return 0
	}
	if !*stdioV1 {
		_, _ = fmt.Fprintln(stderr, "alma-delivery: refusing to start without --stdio-v1 (must be supervised by server-go)")
		return 2
	}
	if os.Getenv("ALMA_DISABLE_COLLAB_AVATAR") == "1" {
		_, _ = fmt.Fprintln(stderr, "alma-delivery: disabled by ALMA_DISABLE_COLLAB_AVATAR=1")
		return 3
	}

	storeDir := filepath.Join(*dataDir, "collab-avatars")
	lDir := strings.TrimSpace(*lockDir)
	if lDir == "" {
		lDir = filepath.Join(storeDir, "locks")
	}

	store, err := delivery.OpenStore(storeDir)
	if err != nil {
		_, _ = fmt.Fprintf(stderr, "alma-delivery: open store: %v\n", err)
		return 1
	}
	if _, merr := store.MigrateLegacy(storeDir); merr != nil {
		_, _ = fmt.Fprintf(stderr, "alma-delivery: migrate legacy warning: %v\n", merr)
	}

	bridge := &delivery.RuntimeBridge{
		StoreDir: storeDir,
	}
	runner := delivery.NewStandaloneRunner(delivery.StandaloneRunnerConfig{
		Store:         store,
		Bridge:        bridge,
		StoreDir:      storeDir,
		ModelAPIKeyFn: newLocalModelResolver(storeDir),
	})
	engine, err := delivery.NewEngine(delivery.EngineConfig{
		Store:          store,
		RevokeSyncer:   bridge,
		ClaimedInspect: bridge,
		Executor:       runner,
	})
	if err != nil {
		_, _ = fmt.Fprintf(stderr, "alma-delivery: init engine: %v\n", err)
		return 1
	}

	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()

	err = delivery.ServeStdioV1(ctx, stdin, stdout, delivery.StdioServerConfig{
		LockDir:            lDir,
		ExpectedUserRef:    *expectUser,
		ExpectedProfileRef: *expectProfile,
		Engine:             engine,
		LogWriter:          stderr,
	})
	if err != nil {
		_, _ = fmt.Fprintf(stderr, "alma-delivery: %v\n", err)
		return 1
	}
	return 0
}

// newLocalModelResolver reads local BYOK provider endpoints/keys on demand from
// ALMA_AVATAR_MODEL_FILE (or <storeDir>/model-providers.json) without ever logging
// keys or persisting secrets into grant files (P1-3).
func newLocalModelResolver(storeDir string) func(providerID string) (string, string, bool) {
	return func(providerID string) (string, string, bool) {
		providerID = strings.TrimSpace(providerID)
		if providerID == "" {
			return "", "", false
		}
		path := strings.TrimSpace(os.Getenv("ALMA_AVATAR_MODEL_FILE"))
		if path == "" {
			path = filepath.Join(storeDir, "model-providers.json")
		}
		raw, err := os.ReadFile(path)
		if err != nil {
			return "", "", false
		}
		var entries []struct {
			ID      string `json:"id"`
			BaseURL string `json:"baseUrl"`
			APIKey  string `json:"apiKey"`
		}
		if json.Unmarshal(raw, &entries) != nil {
			return "", "", false
		}
		for _, e := range entries {
			if e.ID == providerID && strings.TrimSpace(e.BaseURL) != "" {
				return strings.TrimSpace(e.BaseURL), strings.TrimSpace(e.APIKey), true
			}
		}
		return "", "", false
	}
}

func main() {
	os.Exit(run(os.Args[1:], os.Stdin, os.Stdout, os.Stderr))
}
