//go:build js

package app

import (
	"context"

	"github.com/yetone/alma/desktop-native/internal/api"
	"github.com/yetone/alma/desktop-native/internal/delivery"
)

// deliveryController is disabled in web/WASM builds (ARC 1.2: WASM must never start worker).
type deliveryController struct {
	modeUpgrade map[string]delivery.PilotMode
}

func (a *App) ensureDeliveryController() *deliveryController                         { return nil }
func (a *App) deliveryCtx() (context.Context, context.CancelFunc)                    { return context.WithCancel(context.Background()) }
func (a *App) deliveryManagedBySidecar() bool                                        { return false }
func (a *App) deliveryClearSessionCache()                                            {}
func (a *App) deliveryRefresh(_ bool)                                                {}
func (a *App) deliveryRefreshSync(_ context.Context) error                           { return delivery.ErrWASMDisabled }
func (a *App) deliveryStatus() delivery.EngineStatusSnapshot                         { return delivery.EngineStatusSnapshot{} }
func (a *App) deliveryClusterStatus() (api.ClusterStatusResp, bool)                  { return api.ClusterStatusResp{}, false }
func (a *App) deliveryLastError() string                                             { return "" }
func (a *App) deliveryHasScopes() bool                                               { return false }
func (a *App) deliveryHasActiveBackground() bool                                     { return false }
func (a *App) deliverySyncGrant(_ string, _ avatarGrant)                             {}
func (a *App) deliverySyncGrantWithConfirm(_ string, _ avatarGrant, _ bool)          {}
func (a *App) deliveryNoteForeground(_ bool, _ delivery.LeaveReason)                 {}
func (a *App) deliveryNoteForegroundForProject(_ string, _ bool, _ delivery.LeaveReason) {}
func (a *App) deliveryExplicitStopAll()                                              {}
func (a *App) deliveryIngestProjectEvent(_, _, _, _ string)                          {}
func (a *App) deliveryPauseAll(_ string)                                             {}
func (a *App) deliveryAwayRecap() delivery.AwayRecapSnapshot                         { return delivery.AwayRecapSnapshot{} }
func (a *App) deliverySendCommand(_ string, _ int64, _ string, _ any) delivery.Result {
	return delivery.EncodeResult("", delivery.StatusRejected, map[string]string{"error": "disabled in wasm"})
}
