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

	"github.com/gin-gonic/gin"

	"github.com/kadragon/opendata-proxy/internal/proxy"
	"github.com/kadragon/opendata-proxy/internal/services"
)

const (
	// Leave time to write the 504 once the upstream budget is spent.
	writeTimeout = proxy.UpstreamBudget + 2*time.Second

	// Let requests accepted before SIGTERM finish. stop_grace_period in
	// docker-compose.yaml must stay longer, or Docker kills the process first.
	shutdownTimeout = writeTimeout
)

func main() {
	slog.SetDefault(slog.New(slog.NewJSONHandler(os.Stdout, nil)))

	authKey := mustEnv("AUTH_API_KEY")
	serviceKey := mustEnv("DATAGOKR_SERVICEKEY")

	port := os.Getenv("PORT")
	if port == "" {
		port = "3000"
	}

	gin.SetMode(gin.ReleaseMode)
	srv := newServer(":"+port, newRouter(authKey, proxy.NewUpstream(serviceKey, nil)))

	ctx, stop := signal.NotifyContext(context.Background(), syscall.SIGINT, syscall.SIGTERM)

	serveErr := make(chan error, 1)
	go func() {
		slog.Info("server starting", "port", port)
		if err := srv.ListenAndServe(); err != nil && !errors.Is(err, http.ErrServerClosed) {
			serveErr <- err
		}
	}()

	select {
	case <-ctx.Done():
		stop()
		slog.Info("shutting down gracefully")
	case err := <-serveErr:
		// ListenAndServe failed to bind; release the signal handler, log, and
		// exit non-zero. Serving never began, so there is nothing to gracefully
		// shut down — exit directly rather than running the shutdown path.
		stop()
		slog.Error("listen failed", "err", err)
		os.Exit(1)
	}

	shutdownCtx, cancel := context.WithTimeout(context.Background(), shutdownTimeout)
	if err := srv.Shutdown(shutdownCtx); err != nil {
		cancel()
		slog.Error("forced shutdown", "err", err)
		os.Exit(1)
	}
	cancel()
}

func mustEnv(k string) string {
	v := os.Getenv(k)
	if v == "" {
		slog.Error("missing required env var", "name", k)
		os.Exit(1)
	}
	return v
}

func newServer(addr string, handler http.Handler) *http.Server {
	return &http.Server{
		Addr:              addr,
		Handler:           handler,
		MaxHeaderBytes:    32 << 10,
		ReadTimeout:       10 * time.Second,
		WriteTimeout:      writeTimeout,
		IdleTimeout:       60 * time.Second,
		ReadHeaderTimeout: 10 * time.Second,
	}
}

func newRouter(authKey string, up *proxy.Upstream) *gin.Engine {
	r := gin.New()
	r.RedirectTrailingSlash = false
	r.Use(recoverRequest)

	r.GET("/health", func(c *gin.Context) {
		c.JSON(http.StatusOK, gin.H{"status": "ok"})
	})

	r.Use(proxy.AuthMiddleware(authKey), proxy.RequestLimits())

	services.RegisterAll(r, func(p services.HandlerParams) gin.HandlerFunc {
		return proxy.NewHandler(up, p.BaseURL+p.Path)
	})

	r.NoRoute(proxy.NewCatchAllHandler(up, "https://apis.data.go.kr", services.DirectPrefixes))

	return r
}

// Gin recovery swallows http.ErrAbortHandler and can dump request headers.
// Let net/http terminate partial streams and keep credentials out of logs.
func recoverRequest(c *gin.Context) {
	defer func() {
		if v := recover(); v != nil {
			err, _ := v.(error)
			if errors.Is(err, http.ErrAbortHandler) || c.Writer.Written() {
				panic(http.ErrAbortHandler)
			}
			slog.Error("request panic")
			c.AbortWithStatus(http.StatusInternalServerError)
		}
	}()
	c.Next()
}
