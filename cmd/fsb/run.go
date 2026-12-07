package main

import (
	"context"
	"errors"
	"fmt"
	"net"
	"net/http"
	"os"
	"os/signal"
	"syscall"
	"time"

	"EverythingSuckz/fsb/config"
	"EverythingSuckz/fsb/internal/bot"
	"EverythingSuckz/fsb/internal/commands"
	"EverythingSuckz/fsb/internal/routes"
	"EverythingSuckz/fsb/internal/stream"
	"EverythingSuckz/fsb/internal/types"
	"EverythingSuckz/fsb/internal/utils"
	"github.com/gin-gonic/gin"
	"github.com/spf13/cobra"
	"go.uber.org/zap"
)

var runCmd = &cobra.Command{Use: "run", Short: "Run the Telegram bot and HTTP service", DisableSuggestions: true, RunE: runApp}
var startTime = time.Now()

func runApp(cmd *cobra.Command, args []string) error {
	utils.InitLogger(false)
	config.Load(utils.Logger, cmd)
	cfg := config.ValueOf
	utils.InitLogger(cfg.Dev)
	log := utils.Logger
	timeout := time.Duration(cfg.StreamTimeoutSec) * time.Second
	pool := stream.NewPool(cfg.StreamConcurrency, cfg.StreamBufferCount, timeout, cfg.StreamMaxRetries)
	ready := make(chan struct{})
	mediaReady := make(chan struct{})
	workers := new(bot.Workers)
	server := &http.Server{Handler: getRouter(log, pool, workers, ready, mediaReady), ReadHeaderTimeout: 10 * time.Second, IdleTimeout: 90 * time.Second}
	listener, err := net.Listen("tcp", fmt.Sprintf(":%d", cfg.Port))
	if err != nil {
		return err
	}
	ctx, stop := signal.NotifyContext(cmd.Context(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	served := make(chan error, 1)
	go func() { served <- server.Serve(listener) }()
	log.Info("HTTP server listening", zap.Int("port", cfg.Port))
	startFailed := make(chan error, 1)
	go func() {
		err := bot.RunMain(ctx, func(main *bot.StreamClient) {
			log.Info("Main bot online", zap.String("username", main.Self.Username))
			workers.Start(ctx, log, main, cfg.MultiTokens)
			close(mediaReady)
			go bot.StartUserBot(ctx, log, workers)
			info := commands.Status{Started: startTime, Version: versionString, Accounts: workers.Status}
			go commands.Run(ctx, log, main, info, func(f *types.File) {
				pool.Prime(ctx, f, main.GetFile)
				for _, helper := range workers.Clients()[1:] {
					helper.WarmMedia(ctx, f.DCID, timeout)
				}
			}, func() {
				close(ready)
				log.Info("Streaming service and Telegram menu ready", zap.Int("accounts", len(workers.Clients())))
			})
		})
		if ctx.Err() == nil {
			startFailed <- fmt.Errorf("main Telegram bot: %w", err)
		}
	}()
	select {
	case err := <-startFailed:
		_ = server.Close()
		return err
	case err := <-served:
		if errors.Is(err, http.ErrServerClosed) {
			return nil
		}
		return err
	case <-ctx.Done():
		shutdown, cancel := context.WithTimeout(context.Background(), 15*time.Second)
		defer cancel()
		err := server.Shutdown(shutdown)
		if err != nil {
			_ = server.Close()
		}
		return err
	}
}

func getRouter(log *zap.Logger, pool *stream.Pool, workers *bot.Workers, ready, mediaReady <-chan struct{}) *gin.Engine {
	if config.ValueOf.Dev {
		gin.SetMode(gin.DebugMode)
	} else {
		gin.SetMode(gin.ReleaseMode)
	}
	router := gin.New()
	router.Use(gin.Recovery())
	router.GET("/", func(c *gin.Context) {
		c.JSON(http.StatusOK, types.RootResponse{Message: "Server is running.", Ok: true, Uptime: utils.TimeFormat(uint64(time.Since(startTime).Seconds())), Version: versionString})
	})
	router.GET("/healthz", func(c *gin.Context) { c.Status(http.StatusOK) })
	router.GET("/readyz", func(c *gin.Context) {
		select {
		case <-ready:
			c.Status(http.StatusOK)
		default:
			c.Status(http.StatusServiceUnavailable)
		}
	})
	router.Use(func(c *gin.Context) {
		select {
		case <-mediaReady:
			c.Next()
		default:
			c.Header("Retry-After", "2")
			c.AbortWithStatus(http.StatusServiceUnavailable)
		}
	})
	routes.Load(log, router, pool, workers)
	return router
}
