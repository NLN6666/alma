//go:build !js

// alma-delivery is the per-OS-user background delivery worker spawned solely by
// server-go (when explicitly opted in) via private inherited stdin/stdout using
// the --stdio-v1 line-delimited JSON contract.
//
// Security boundaries:
//   - NEVER opens a public port and NEVER writes protocol frames to stderr.
//   - NEVER opens its own SSE connection: server-go's deliveryevents.Broker is
//     the SOLE SSE subscriber and pushes normalized event_hint / session_state
//     frames over private stdin.
//   - Room goal completion uses ONLY the ephemeral per-launch completion token
//     ALMA_DELIVERY_COMPLETION_TOKEN via X-Alma-Delivery-Completion to loopback
//     ALMA_SERVER_URL/api/delivery/rooms/{roomId}/goal/tasks/{goalTaskId}/project-completion
//     and strictly validates the authoritative response fields.
package main

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/url"
	"os"
	"os/signal"
	"path/filepath"
	"runtime"
	"strings"
	"syscall"
	"time"

	"github.com/yetone/alma/desktop-native/internal/delivery"
)

const (
	envCompletionToken       = "ALMA_DELIVERY_COMPLETION_TOKEN"
	deliveryCompletionHeader = "X-Alma-Delivery-Completion"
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
		Store:          store,
		Bridge:         bridge,
		StoreDir:       storeDir,
		ModelAPIKeyFn:  newLocalModelResolver(storeDir),
		CompleteGoalFn: newStandaloneGoalCompleter(),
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

func isLoopbackServerURL(raw string) bool {
	u, err := url.Parse(strings.TrimSpace(raw))
	if err != nil || u.User != nil || (u.Scheme != "http" && u.Scheme != "https") {
		return false
	}
	host := u.Hostname()
	if strings.EqualFold(host, "localhost") {
		return true
	}
	ip := net.ParseIP(host)
	return ip != nil && ip.IsLoopback()
}

// newStandaloneGoalCompleter wires authoritative same-cycle Room/goal completion
// projection into alma-delivery (B21) matching server-go's delivery_p12.go:
//   - Route: POST <loopback ALMA_SERVER_URL>/api/delivery/rooms/{roomId}/goal/tasks/{goalTaskId}/project-completion
//   - Auth:  ONLY ephemeral X-Alma-Delivery-Completion (from ALMA_DELIVERY_COMPLETION_TOKEN).
//            If either ALMA_SERVER_URL (loopback) or ALMA_DELIVERY_COMPLETION_TOKEN is absent,
//            Room completion stays disabled and returns an error so the run pauses in compensation.
//   - Response validation: strictly requires HTTP 200 and ok==true, status=="applied",
//     matching roomId, goalTaskId, cycle, and receipt.
func isHex64(s string) bool {
	if len(s) != 64 {
		return false
	}
	for i := 0; i < len(s); i++ {
		c := s[i]
		if !((c >= '0' && c <= '9') || (c >= 'a' && c <= 'f')) {
			return false
		}
	}
	return true
}

func newStandaloneGoalCompleter() func(ctx context.Context, sc delivery.ScopeRecord, taskID, executionID string, cycle int64, taskVersion, receiptID string) error {
	return func(ctx context.Context, sc delivery.ScopeRecord, taskID, executionID string, cycle int64, taskVersion, frozenReceiptID string) error {
		if strings.TrimSpace(sc.GrantRef) == "" {
			return nil
		}
		raw, err := os.ReadFile(sc.GrantRef)
		if err != nil {
			return err
		}
		var doc struct {
			ProjectBot *struct {
				Room   string `json:"room"`
				Goal   string `json:"goal"`
				Task   string `json:"goalTaskId"`
				Policy string `json:"policy"`
				Bot    struct {
					ID string `json:"id"`
				} `json:"bot"`
			} `json:"projectBot"`
		}
		if err := json.Unmarshal(raw, &doc); err != nil || doc.ProjectBot == nil || doc.ProjectBot.Room == "" || doc.ProjectBot.Goal == "" {
			return nil
		}
		serverBase := strings.TrimRight(strings.TrimSpace(os.Getenv("ALMA_SERVER_URL")), "/")
		if serverBase == "" {
			return errors.New("delivery: room_completion_disabled (ALMA_SERVER_URL not set)")
		}
		if !isLoopbackServerURL(serverBase) {
			return errors.New("delivery: refusing room completion to non-loopback ALMA_SERVER_URL")
		}
		compToken := strings.TrimSpace(os.Getenv(envCompletionToken))
		if compToken == "" {
			return errors.New("delivery: room_completion_disabled (ALMA_DELIVERY_COMPLETION_TOKEN not set)")
		}
		if strings.TrimSpace(executionID) == "" || cycle <= 0 || strings.TrimSpace(taskVersion) == "" {
			return errors.New("delivery: room_completion_invalid_cycle_or_execution")
		}

		// B21 / GRP07: Generate exact 64-hex receipt + 64-byte .done proof file matching
		// desktop-native/internal/app/collab_avatar_runner.go & server-go/internal/bots/project_tasks.go.
		swarmPath := strings.TrimSpace(os.Getenv("ALMA_SWARM_FILE"))
		if swarmPath == "" || !filepath.IsAbs(swarmPath) {
			return errors.New("delivery: room_completion_disabled (absolute ALMA_SWARM_FILE required for .done proof)")
		}
		swarmRaw, serr := os.ReadFile(swarmPath)
		if serr != nil {
			return fmt.Errorf("delivery: read ALMA_SWARM_FILE: %w", serr)
		}
		var profiles []struct {
			Panel     string            `json:"panel"`
			User      string            `json:"user"`
			Project   string            `json:"project"`
			RoomID    string            `json:"roomId"`
			GoalTasks map[string]string `json:"goalTasks"`
		}
		if err := json.Unmarshal(swarmRaw, &profiles); err != nil {
			return fmt.Errorf("delivery: parse ALMA_SWARM_FILE: %w", err)
		}
		roomID := strings.TrimSpace(doc.ProjectBot.Room)
		policyDigest := projectDoneDigest(swarmPath, string(swarmRaw))
		if strings.TrimSpace(doc.ProjectBot.Policy) != "" && strings.TrimSpace(doc.ProjectBot.Policy) != policyDigest {
			return errors.New("delivery: room_completion_policy_digest_mismatch")
		}
		normPanel := strings.TrimRight(strings.ToLower(strings.TrimSpace(sc.Panel)), "/")
		var goalTaskID, bindingDigest string
		for _, p := range profiles {
			if strings.TrimRight(strings.ToLower(strings.TrimSpace(p.Panel)), "/") != normPanel ||
				p.User != sc.User || p.Project != sc.Project || p.RoomID != roomID {
				continue
			}
			if mapped := strings.TrimSpace(p.GoalTasks[taskID]); mapped != "" {
				goalTaskID = mapped
				bindingDigest = projectDoneDigest("project-task-v1", p.Panel, p.User, p.Project, taskID, roomID, goalTaskID)
				break
			}
		}
		if goalTaskID == "" || bindingDigest == "" {
			return errors.New("delivery: room_completion_binding_not_found_in_swarm_policy")
		}
		memberEpoch := sc.MemberEpoch
		if memberEpoch <= 0 {
			memberEpoch = 1
		}
		// Exact 64 lowercase hex characters (^[0-9a-f]{64}$). Reuse the frozen receiptID
		// persisted in StandalonePendingGoalCompletion BEFORE the first POST so lost-reply
		// compensation replays the exact original receipt even if taskVersion bumped (P1-1 / B21).
		receiptID := strings.TrimSpace(frozenReceiptID)
		if !isHex64(receiptID) {
			receiptID = projectDoneDigest(
				"project-receipt-v1",
				sc.Panel,
				sc.User,
				sc.Project,
				taskID,
				executionID,
				fmt.Sprint(cycle),
				doc.ProjectBot.Goal,
				doc.ProjectBot.Bot.ID,
				taskVersion,
			)
		}
		usageDir := swarmPath + ".usage"
		if err := os.MkdirAll(usageDir, 0o700); err != nil {
			return fmt.Errorf("delivery: create proof dir: %w", err)
		}
		proofPath := filepath.Join(usageDir, receiptID+".done")
		proof := projectDoneDigest("project-done-v1", receiptID, policyDigest, bindingDigest, doc.ProjectBot.Goal, doc.ProjectBot.Bot.ID, taskVersion)
		if err := os.WriteFile(proofPath, []byte(proof), 0o600); err != nil {
			return fmt.Errorf("delivery: write .done proof file: %w", err)
		}
		defer os.Remove(proofPath)

		body, err := json.Marshal(map[string]any{
			"key": map[string]any{
				"instanceId":  sc.Panel,
				"userId":      sc.User,
				"projectId":   sc.Project,
				"deviceId":    sc.DeviceID,
				"memberEpoch": memberEpoch,
			},
			"receipt":     receiptID,
			"goal":        doc.ProjectBot.Goal,
			"owner":       doc.ProjectBot.Bot.ID,
			"version":     taskVersion,
			"cycle":       cycle,
			"panelStatus": "Done",
			"taskId":      taskID,
			"executionId": executionID,
		})
		if err != nil {
			return err
		}
		endpoint := fmt.Sprintf("%s/api/delivery/rooms/%s/goal/tasks/%s/project-completion",
			serverBase, url.PathEscape(roomID), url.PathEscape(goalTaskID))
		req, err := http.NewRequestWithContext(ctx, http.MethodPost, endpoint, bytes.NewReader(body))
		if err != nil {
			return err
		}
		req.Header.Set("Content-Type", "application/json")
		req.Header.Set(deliveryCompletionHeader, compToken)

		hc := &http.Client{
			Timeout: 10 * time.Second,
			CheckRedirect: func(*http.Request, []*http.Request) error {
				return http.ErrUseLastResponse
			},
		}
		resp, err := hc.Do(req)
		if err != nil {
			return err
		}
		defer resp.Body.Close()
		respRaw, rerr := io.ReadAll(io.LimitReader(resp.Body, 1<<20))
		if rerr != nil {
			return fmt.Errorf("delivery: read room completion response: %w", rerr)
		}
		if resp.StatusCode >= 300 && resp.StatusCode < 400 {
			return fmt.Errorf("delivery: room project-completion redirect rejected (%d)", resp.StatusCode)
		}
		if resp.StatusCode != http.StatusOK {
			return fmt.Errorf("delivery: room project-completion rejected (HTTP %d): %s", resp.StatusCode, strings.TrimSpace(string(respRaw)))
		}
		var ack struct {
			OK         bool   `json:"ok"`
			Status     string `json:"status"`
			RoomID     string `json:"roomId"`
			GoalTaskID string `json:"goalTaskId"`
			Cycle      int64  `json:"cycle"`
			Receipt    string `json:"receipt"`
		}
		if err := json.Unmarshal(respRaw, &ack); err != nil {
			return fmt.Errorf("delivery: room completion invalid JSON response: %w", err)
		}
		if !ack.OK || ack.Status != "applied" || ack.RoomID != roomID || ack.GoalTaskID != goalTaskID || ack.Cycle != cycle || ack.Receipt != receiptID {
			return fmt.Errorf("delivery: room completion verification mismatch (ok=%v status=%q room=%q goalTask=%q cycle=%d receipt=%q)",
				ack.OK, ack.Status, ack.RoomID, ack.GoalTaskID, ack.Cycle, ack.Receipt)
		}
		return nil
	}
}

func projectDoneDigest(parts ...string) string {
	sum := sha256.Sum256([]byte(strings.Join(parts, "\x00")))
	return hex.EncodeToString(sum[:])
}

func main() {
	os.Exit(run(os.Args[1:], os.Stdin, os.Stdout, os.Stderr))
}
