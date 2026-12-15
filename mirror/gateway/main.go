// Command osai-mirror-gateway serves a read-only, live mirror of two fixed public Mattermost
// channels (Rocky Linux OSAI General and Web) to anonymous browsers running the native
// Mattermost webapp. It holds one upstream session token server-side, answers only an
// allowlist of GET reads scoped to those channels, and fans out one filtered upstream websocket.
package main

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"log"
	"net/http"
	"os"
	"os/signal"
	"runtime/debug"
	"syscall"
	"time"
)

func main() {
	cfgPath := flag.String("config", "", "path to config.json")
	check := flag.Bool("check", false, "validate token and access once, print the pinned ids, exit")
	flag.Parse()
	if *cfgPath == "" {
		log.Fatal("-config is required")
	}
	if os.Getenv("GOMEMLIMIT") == "" {
		debug.SetMemoryLimit(350 << 20)
	}
	cfg, err := loadConfig(*cfgPath, *check)
	if err != nil {
		log.Fatal(err)
	}
	token, err := readToken(cfg.TokenFile)
	if err != nil {
		log.Fatal(err)
	}
	g := newGateway(cfg, token)
	if *check {
		os.Exit(runCheck(g))
	}

	ctx, stop := signal.NotifyContext(context.Background(), syscall.SIGINT, syscall.SIGTERM)
	defer stop()
	go g.run(ctx)
	go func() {
		t := time.NewTicker(time.Minute)
		defer t.Stop()
		for {
			select {
			case <-ctx.Done():
				return
			case <-t.C:
				g.up.cache.sweep()
			}
		}
	}()

	srv := &http.Server{
		Addr:              cfg.Listen,
		Handler:           g.handler(),
		ReadHeaderTimeout: 10 * time.Second,
		IdleTimeout:       120 * time.Second,
		MaxHeaderBytes:    16 << 10,
	}
	go func() {
		<-ctx.Done()
		sctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		g.hub.closeAll()
		srv.Shutdown(sctx)
	}()
	log.Printf("listening on %s", cfg.Listen)
	if err := srv.ListenAndServe(); err != nil && !errors.Is(err, http.ErrServerClosed) {
		log.Fatal(err)
	}
}

// runCheck validates General and Web once and prints only non-sensitive facts: the result, the
// pinned ids, the upstream version and its CollapsedThreads mode. Exit 0 ok, 2 token rejected,
// 3 General access lost or pin mismatch, 4 Web unavailable (one generic result, no detail),
// 5 upstream attribute-based access control not explicitly off, 1 other.
func runCheck(g *gateway) int {
	ctx, cancel := context.WithTimeout(context.Background(), 60*time.Second)
	defer cancel()
	err := g.validate(ctx, true)
	web := false
	if err == nil {
		_, err = g.checkWeb(ctx)
		web = true
	}
	out := map[string]any{"result": "ok"}
	code := 0
	if web && errors.Is(err, errAccessLost) {
		out["result"], code = "web_unavailable", 4
	} else if err != nil {
		out["result"] = reasonFor(err)
		code = map[string]int{"token_rejected": 2, "access_lost": 3, "abac_active": 5}[reasonFor(err)]
		if code == 0 {
			code = 1
		}
	} else {
		out["team_id"], out["channel_id"], out["web_channel_id"] = g.teamID, g.channelID, g.webID
		out["upstream_version"] = g.cur.config["Version"]
		out["collapsed_threads"] = g.cur.config["CollapsedThreads"] // from the same config/client read
	}
	fmt.Println(string(mustJSON(out)))
	return code
}
