package main

import (
	"fmt"
	"net/http"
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

var runCmd = &cobra.Command{
	Use:                "run",
	Short:              "Run the bot with the given configuration.",
	DisableSuggestions: false,
	Run:                runApp,
}

var startTime time.Time = time.Now()

func runApp(cmd *cobra.Command, args []string) {
	// Initialize logging before reading the environment.
	utils.InitLogger(false)
	config.Load(utils.Logger, cmd)
	// reinitialize with correct dev mode
	utils.InitLogger(config.ValueOf.Dev)
	log := utils.Logger
	mainLogger := log.Named("Main")
	mainLogger.Info("Starting server")
	cfg := config.ValueOf
	timeout := time.Duration(cfg.StreamTimeoutSec) * time.Second
	pool := stream.NewPool(cfg.StreamConcurrency, cfg.StreamBufferCount, timeout, cfg.StreamMaxRetries)
	router := getRouter(log, pool)

	mainBot, err := bot.StartClient(log)
	if err != nil {
		log.Sugar().Fatalf("Failed to start main bot: %v", err)
	}
	ready := make(chan struct{})
	botCtx := mainBot.CreateContext()
	commands.Load(log, mainBot.Dispatcher, func(file *types.File) {
		select {
		case <-ready:
		default:
			return
		}
		clients := bot.GetAllClients()
		pool.Prime(botCtx, file, clients[0].GetFile)
		for _, helper := range clients[1:] {
			helper.WarmMedia(botCtx, file.DCID, timeout)
		}
	})
	bot.StartWorkers(log, mainBot)
	close(ready)
	bot.StartUserBot(log)
	mainLogger.Info("Server started", zap.Int("port", config.ValueOf.Port))
	mainLogger.Info("File Stream Bot", zap.String("version", versionString))
	mainLogger.Sugar().Infof("Server is running at %s", config.ValueOf.Host)
	err = router.Run(fmt.Sprintf(":%d", config.ValueOf.Port))
	if err != nil {
		mainLogger.Sugar().Fatalf("Server failed to start: %v", err)
	}
}

func getRouter(log *zap.Logger, pool *stream.Pool) *gin.Engine {
	if config.ValueOf.Dev {
		gin.SetMode(gin.DebugMode)
	} else {
		gin.SetMode(gin.ReleaseMode)
	}
	router := gin.Default()
	router.Use(gin.ErrorLogger())
	router.GET("/", func(ctx *gin.Context) {
		ctx.JSON(http.StatusOK, types.RootResponse{
			Message: "Server is running.",
			Ok:      true,
			Uptime:  utils.TimeFormat(uint64(time.Since(startTime).Seconds())),
			Version: versionString,
		})
	})
	routes.Load(log, router, pool)
	return router
}
