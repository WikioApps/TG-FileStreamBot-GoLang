package utils

import (
	"os"
	"time"

	"go.uber.org/zap"
	"go.uber.org/zap/zapcore"
)

var Logger *zap.Logger

func InitLogger(debugMode bool) {
	customTimeEncoder := func(t time.Time, enc zapcore.PrimitiveArrayEncoder) {
		layout := "02/01/2006 03:04:05 PM"
		if debugMode {
			layout = "02/01/2006 03:04:05.000 PM"
		}
		enc.AppendString(t.Format(layout))
	}
	consoleConfig := zap.NewDevelopmentEncoderConfig()
	consoleConfig.EncodeLevel = zapcore.CapitalColorLevelEncoder
	consoleConfig.EncodeTime = customTimeEncoder
	consoleEncoder := zapcore.NewConsoleEncoder(consoleConfig)

	var consoleLevel zapcore.Level
	if debugMode {
		consoleLevel = zapcore.DebugLevel
	} else {
		consoleLevel = zapcore.InfoLevel
	}

	core := zapcore.NewCore(consoleEncoder, zapcore.Lock(os.Stdout), consoleLevel)

	Logger = zap.New(core, zap.AddStacktrace(zapcore.FatalLevel))
}
