package innertubex

// LogLevel identifies the severity of a library log event.
type LogLevel int

const (
	LogLevelDebug LogLevel = iota
	LogLevelInfo
	LogLevelWarn
	LogLevelError
)

// String returns the uppercase label for the log level.
func (l LogLevel) String() string {
	switch l {
	case LogLevelDebug:
		return "DEBUG"
	case LogLevelInfo:
		return "INFO"
	case LogLevelWarn:
		return "WARN"
	case LogLevelError:
		return "ERROR"
	default:
		return "UNKNOWN"
	}
}

// LogEvent carries a sanitized diagnostic event emitted by InnerTubeX.
// Secrets (cookies, auth tokens, PO tokens, signed URLs, media titles) must
// never be placed in Message or Details.
type LogEvent struct {
	Level   LogLevel
	Tag     string
	Message string
	MediaID string
	Details map[string]string
}

// Logger receives sanitized library diagnostic events.
type Logger interface {
	Log(event LogEvent)
}

// LoggerFunc adapts a plain function to Logger.
type LoggerFunc func(event LogEvent)

func (f LoggerFunc) Log(event LogEvent) {
	if f != nil {
		f(event)
	}
}

type nopLogger struct{}

func (nopLogger) Log(LogEvent) {}

// NopLogger discards all log events.
var NopLogger Logger = nopLogger{}

func logEvent(l Logger, level LogLevel, tag, message, mediaID string, details map[string]string) {
	if l == nil {
		return
	}
	l.Log(LogEvent{
		Level:   level,
		Tag:     tag,
		Message: message,
		MediaID: mediaID,
		Details: details,
	})
}

func (c *InnerTube) logD(tag, msg string) {
	logEvent(c.logger, LogLevelDebug, tag, msg, "", nil)
}

func (c *InnerTube) logW(tag, msg string) {
	logEvent(c.logger, LogLevelWarn, tag, msg, "", nil)
}
