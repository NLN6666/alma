// alma-center is the optional standalone P13 center HTTP gateway backed by a
// shared SQLite database (WAL mode). It never stores personal model credentials
// and holds no task execution authority.
package main

import (
	"context"
	"flag"
	"log"
	"net/http"
	"os"
	"os/signal"
	"syscall"
	"time"

	"github.com/yetone/alma/server-go/internal/clusterserver"
	"github.com/yetone/alma/server-go/internal/store"
)

func main() {
	addr := flag.String("addr", "127.0.0.1:0", "listen address (default loopback ephemeral port)")
	dbPath := flag.String("db", "", "path to shared SQLite database file (required)")
	panelAuthURL := flag.String("panel-auth-url", os.Getenv("ALMA_CENTER_PANEL_AUTH_URL"), "trusted panel base URL for /api/auth/whoami exchange (https or loopback http)")
	flag.Parse()

	if *dbPath == "" {
		log.Fatal("alma-center: -db path is required")
	}
	db, err := store.Open(*dbPath)
	if err != nil {
		log.Fatalf("alma-center: open shared db: %v", err)
	}
	defer db.Close()

	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()

	var opts []clusterserver.Option
	if *panelAuthURL != "" {
		opts = append(opts, clusterserver.WithPanelAuthURL(*panelAuthURL))
	}
	handler, err := clusterserver.New(ctx, db, opts...)
	if err != nil {
		log.Fatalf("alma-center: init server: %v", err)
	}
	httpSrv := &http.Server{
		Addr:              *addr,
		Handler:           handler,
		ReadHeaderTimeout: 5 * time.Second,
	}
	go func() {
		<-ctx.Done()
		shutCtx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		_ = httpSrv.Shutdown(shutCtx)
	}()
	log.Printf("alma-center: listening on %s (shared db=%s)", *addr, *dbPath)
	if err := httpSrv.ListenAndServe(); err != nil && err != http.ErrServerClosed {
		log.Fatalf("alma-center: serve: %v", err)
	}
}
