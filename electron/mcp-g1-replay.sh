#!/usr/bin/env bash
# Run in Git Bash at repository root with the offline dependencies installed.
set -eu
# Select the cached Go 1.27.3 toolchain on PATH before replay.
export GOTOOLCHAIN=local GOPROXY=off GOSUMDB=off GOWORK=off
G1_GO_BRIDGE=1 G1_RECORD=1 node node_modules/vitest/vitest.mjs run electron/mcp-g1*.test.ts electron/mcp-p0.test.ts electron/go-turn-bridge.test.ts electron/mcp-client*.test.ts electron/mcp-sdk.test.ts electron/mcp-turn-defs.golden.test.ts electron/turn-tool-{gate,keys,set,tokens.golden}.test.ts electron/turn-tools.golden.test.ts electron/tools/toolHooks.*test.ts electron/tools/ptcExecutorTool.go.test.ts electron/tools/activeToolSet.test.ts electron/tool-approval.test.ts electron/tools/nativeValidate.test.ts electron/tools/pluginTools.test.ts electron/headless/go-gates.test.ts --silent --no-cache --reporter=verbose > r2-ts.log 2>&1 # ts
ALMA_MCP_SEARCH=legacy G1_RECORD=1 node node_modules/vitest/vitest.mjs run electron/mcp-g1-runtime.test.ts -t 'C18 fresh' --silent --no-cache --reporter=verbose > r2-legacy.log 2>&1 # legacy
node electron/mcp-g1-build.mjs # build
node electron/mcp-g1-bench.mjs > r2-bench.log 2>&1 # bench
node --test electron/mcp-g1-compare.check.mjs > r2-compare.log 2>&1 # compare
go test -C server-go/tools/p0harness -mod=readonly -count=1 ./... > r2-p0.log 2>&1 # harness
{ go test -C desktop-native -mod=readonly ./internal/app -run '^Test(PanelMCP|CollabWork|CollabDesign|X3CustomCA|CollabPanelWriteScope|CollabSavedEdgeTurn|CollabVisibleAttachments)' -count=1 -v -timeout 90s; for arg in 0 1; do ALMA_TEST_MCP_SSL_FILE=1 GODEBUG=x509sslcertoverrideplatform=$arg go test -C desktop-native -mod=readonly ./internal/app -run '^TestPanelMCPC28Rotation$' -count=1 -v -timeout 60s; done; } > r2-desktop.log 2>&1 # desktop
# Preserve existing package failures. The recorder rejects any new failure.
rc=0
GO_G1_RECORD=1 go test -C server-go -mod=readonly -p 2 -count=1 -timeout 300s -v ./internal/{server,turns,mcpclient,toolpolicy,turnprep,turntools,turnkeys,toolapproval,nodebridge} > r2-final.log 2>&1 || rc=$? # go
if grep -q '^--- FAIL: TestStartupTimeoutFromConfig ' r2-final.log; then go test -C server-go -mod=readonly -count=1 -timeout 300s -v ./internal/mcpclient > r2-retry.log 2>&1; fi # retry
if grep -q '^--- FAIL: TestG136HerdrGoRepairsLostSessionWhenCoreOnline ' r2-final.log; then GO_G1_RECORD=1 go test -C server-go -mod=readonly -count=1 -timeout 300s -v ./internal/server > r2-server.log 2>&1 || rc=$?; fi # serverRetry
node electron/mcp-g1-compare.mjs server-go/docs/go-g1.json > r2-diff.log 2>&1 # diff
node electron/mcp-g1-record.mjs
go test -C server-go -mod=readonly ./internal/server -count=1 -run '^TestG1RecordedCandidate$' -v # verify
exit "$rc"
