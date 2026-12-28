//go:build js

package app

import (
	"context"
	"errors"
	"net/http"
	"time"

	"github.com/yetone/alma/desktop-native/internal/api"
)

type avatarStagedFile struct {
	RelPath  string
	Name     string
	UploadID string
	FileID   string
	Size     int64
}

type avatarRunRecord struct {
	LocalState           string
	ExecutionID          string
	ExecutionCycle       int64
	ExecutionVersion     int64
	LeaseGeneration      int64
	RevisionRound        int
	WorktreePath         string
	BranchName           string
	CommitSHA            string
	HeadSHA              string
	TestPassed           bool
	TestedSnapshotDigest string
	PullNumber           string
	PullBindingID        string
	BoundHeadSHA         string
	SubmissionID         string
	StagedFiles          []avatarStagedFile
	FailureCategory      string
	LastRevisionReason   string
	RepairsSubmissionID  string
	UsedModelRequests    int
	UsedTotalTokens      int64
	UsedCostUSDMicros    int64
	BlockedReason        string
	LastAction           string
}

type avatarRunSummary struct {
	State      string
	Action     string
	Blocked    string
	ModelCalls int
	Stopped    bool
	Run        avatarRunRecord
}

type avatarRunner struct {
	botClient      *api.Client
	StoreDir       string
	DeviceID       string
	MCPFile        string
	GitCredFile    string
	HTTPClient     *http.Client
	TrustChecker   func(rootID string) bool
	ProviderLookup func(ctx context.Context, providerID string) (api.ProvConfig, bool)
	NowFn          func() time.Time
	PrimaryRepoDir string
	RemoteName     string
}

func (r *avatarRunner) ReconcileAndStep(_ context.Context, _ string, _ linkIdentity, _ string) (avatarRunSummary, error) {
	return avatarRunSummary{State: "Paused", Blocked: "EXECUTION_DISABLED", Stopped: true}, errors.New("web build does not run local project avatar")
}
func (r *avatarRunner) runPath(_ string, _ linkIdentity) string { return "" }
func loadAvatarRun(_ string) (avatarRunRecord, bool, error) {
	return avatarRunRecord{}, false, nil
}
