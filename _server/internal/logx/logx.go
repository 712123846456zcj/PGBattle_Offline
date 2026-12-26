// Package logx 提供轻量分级日志：控制台 + 单文件，按大小滚动一份 .1 备份。
package logx

import (
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"time"
)

type Level int

const (
	Debug Level = iota
	Info
	Warn
	Error
)

func ParseLevel(s string) Level {
	switch strings.ToLower(strings.TrimSpace(s)) {
	case "debug", "dbg":
		return Debug
	case "warn", "warning", "wrn":
		return Warn
	case "error", "err":
		return Error
	default:
		return Info
	}
}

func (l Level) String() string {
	switch l {
	case Debug:
		return "DBG"
	case Warn:
		return "WRN"
	case Error:
		return "ERR"
	default:
		return "INF"
	}
}

// Logger 并发安全。Nil 指针上的调用会被忽略，便于可选注入。
type Logger struct {
	mu       sync.Mutex
	path     string
	maxBytes int64
	level    Level
	f        *os.File
	size     int64
	console  bool
}

// New 打开（必要时创建）日志文件，maxMB<=0 时按 16MB 滚动。
func New(path string, level Level, maxMB int) (*Logger, error) {
	if maxMB <= 0 {
		maxMB = 16
	}
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		return nil, err
	}
	f, err := os.OpenFile(path, os.O_CREATE|os.O_WRONLY|os.O_APPEND, 0o644)
	if err != nil {
		return nil, err
	}
	l := &Logger{path: path, maxBytes: int64(maxMB) << 20, level: level, f: f, console: true}
	if st, err := f.Stat(); err == nil {
		l.size = st.Size()
	}
	return l, nil
}

// NewDiscard 返回不落盘的日志器，用于自检。
func NewDiscard(level Level) *Logger { return &Logger{level: level, maxBytes: 1 << 20} }

func (l *Logger) SetConsole(on bool) {
	if l == nil {
		return
	}
	l.mu.Lock()
	l.console = on
	l.mu.Unlock()
}

func (l *Logger) SetLevel(lv Level) {
	if l == nil {
		return
	}
	l.mu.Lock()
	l.level = lv
	l.mu.Unlock()
}

func (l *Logger) Debugf(format string, args ...any) { l.log(Debug, format, args...) }
func (l *Logger) Infof(format string, args ...any)  { l.log(Info, format, args...) }
func (l *Logger) Warnf(format string, args ...any)  { l.log(Warn, format, args...) }
func (l *Logger) Errorf(format string, args ...any) { l.log(Error, format, args...) }

func (l *Logger) log(lv Level, format string, args ...any) {
	if l == nil || lv < l.level {
		return
	}
	msg := format
	if len(args) > 0 {
		msg = fmt.Sprintf(format, args...)
	}
	line := time.Now().Format("2006-01-02 15:04:05.000") + " " + lv.String() + " " + msg + "\n"

	l.mu.Lock()
	defer l.mu.Unlock()

	if l.console {
		os.Stdout.WriteString(line)
	}
	if l.f == nil {
		return
	}
	n, err := l.f.WriteString(line)
	if err == nil {
		l.size += int64(n)
	}
	if l.size >= l.maxBytes {
		l.rotateLocked()
	}
}

func (l *Logger) rotateLocked() {
	if l.f == nil {
		return
	}
	l.f.Close()
	_ = os.Remove(l.path + ".1")
	_ = os.Rename(l.path, l.path+".1")
	f, err := os.OpenFile(l.path, os.O_CREATE|os.O_WRONLY|os.O_TRUNC, 0o644)
	if err != nil {
		l.f = nil
		return
	}
	l.f = f
	l.size = 0
}

func (l *Logger) Close() error {
	if l == nil {
		return nil
	}
	l.mu.Lock()
	defer l.mu.Unlock()
	if l.f == nil {
		return nil
	}
	err := l.f.Close()
	l.f = nil
	return err
}
