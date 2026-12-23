// Command steam_points_shop serves the Points Shop browser.
//
// Settings come from the environment (see .env.example):
//
//	STEAM_API_KEY  Steam Web API key; without it there are no Owned Games
//	STEAM_PROFILE  your profile link or 17-digit Steam ID
//	LISTEN_ADDR    default 127.0.0.1:8080, reachable from this machine only
//	DATA_DIR       where the catalogue file lives; default ./data
//
// The public version, where visitors use Sign in through Steam instead of STEAM_PROFILE:
//
//	PUBLIC_URL        the site's public address, such as https://shop.example.com; setting it is the switch
//	OPERATOR_CONTACT  optional; shown on the privacy page
package main

import (
	"context"
	"errors"
	"log/slog"
	"net/http"
	"os"
	"os/signal"
	"syscall"
	"time"

	"steam_points_shop/internal/catalogue"
	"steam_points_shop/internal/steamuser"
	"steam_points_shop/internal/web"
)

func main() {
	addr, dir := env("LISTEN_ADDR", "127.0.0.1:8080"), env("DATA_DIR", "data")
	key, profile := os.Getenv("STEAM_API_KEY"), os.Getenv("STEAM_PROFILE")
	if err := os.MkdirAll(dir, 0o755); err != nil {
		slog.Error("cannot use the data folder", "err", err)
		os.Exit(1)
	}
	library := &steamuser.Library{Key: key}
	importer := &catalogue.Importer{Key: key}
	site := &web.Server{Library: library, Contact: os.Getenv("OPERATOR_CONTACT")}
	publicURL := os.Getenv("PUBLIC_URL")
	if publicURL != "" {
		if key == "" {
			slog.Error("PUBLIC_URL is set, but STEAM_API_KEY is not: the public version needs it")
			os.Exit(1)
		}
		signIn, err := steamuser.NewSignIn(publicURL, library)
		if err != nil {
			slog.Error("PUBLIC_URL is not usable", "err", err)
			os.Exit(1)
		}
		if profile != "" {
			slog.Warn("STEAM_PROFILE is ignored: PUBLIC_URL is set, so visitors use Sign in through Steam")
		}
		site.SignIn, site.Identity = signIn, signIn
	} else if key == "" {
		slog.Warn("STEAM_API_KEY is not set: the catalogue is browsable, but there is no Owned Games filter")
		profile = "" // a profile is no use without the key
	}
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()

	if publicURL == "" {
		identity := &steamuser.ConfigIdentity{Profile: profile, Key: key}
		site.Identity = identity
		importer.FallbackNames = func() map[int64]string {
			if id, ok := identity.Account(nil); ok {
				if games, err := library.Owned(ctx, id); err == nil {
					return games.Names
				}
			}
			return nil
		}
	}
	refresher := catalogue.NewRefresher(dir, importer.Import)
	refresher.Load()
	go refresher.Run(ctx)

	site.Store = refresher.Store
	srv := &http.Server{Addr: addr, Handler: site.Handler(), MaxHeaderBytes: 32 << 10,
		ReadHeaderTimeout: 10 * time.Second, ReadTimeout: 15 * time.Second, IdleTimeout: 2 * time.Minute,
		WriteTimeout: 2 * time.Minute} // covers a slow page, a wait for Steam and a slow phone
	drained := make(chan struct{})
	go func() {
		defer close(drained)
		<-ctx.Done()
		shut, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		srv.Shutdown(shut)
	}()
	slog.Info("listening", "addr", addr)
	if err := srv.ListenAndServe(); !errors.Is(err, http.ErrServerClosed) {
		slog.Error("server stopped", "err", err)
		os.Exit(1)
	}
	<-drained // let requests in flight finish
}

func env(name, fallback string) string {
	if v := os.Getenv(name); v != "" {
		return v
	}
	return fallback
}
