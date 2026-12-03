// Package zaplog adapts a zap logger to the client's logging (IMM-2206):
// client.WithLogger takes a standard library *slog.Logger so that package
// client stays standard library only, and this package is the bridge for a
// zap user. Only a program that imports zaplog depends on zap.
//
//	opt, err := zaplog.WithDefaultLogger(true) // zap's development config
//	if err != nil {
//		return err
//	}
//	c := client.New(base, nil, client.WithToken(token), opt)
//
// or, with a zap logger of your own, client.New(base, nil,
// zaplog.WithLogger(logger)). See client.WithLogger for what is logged and
// at which level.
package zaplog

import (
	"context"
	"log/slog"
	"runtime"

	"go.uber.org/zap"
	"go.uber.org/zap/zapcore"

	"github.com/andrewmyhre/huddle/client"
)

// WithLogger is client.WithLogger for a zap logger: the client's records
// go to l, at the matching zap level (slog Debug, Info, Warn and Error to
// zap's). A nil l logs nothing.
func WithLogger(l *zap.Logger) client.Option {
	if l == nil {
		return client.WithLogger(nil)
	}
	return client.WithLogger(slog.New(NewHandler(l)))
}

// WithDefaultLogger is WithLogger with a logger built from zap's
// development config when dev is true (console output, Debug and above)
// and its production config otherwise (JSON, Info and above), with zap's
// sampling turned off: every event is logged as "huddle event", so
// sampling keyed on the message would drop all but a few of them. The
// error is zap's, when the config cannot be built.
func WithDefaultLogger(dev bool) (client.Option, error) {
	l, err := config(dev).Build()
	if err != nil {
		return nil, err
	}
	return WithLogger(l), nil
}

// config is zap's development config when dev, else its production one,
// either way without sampling (the development config has none).
func config(dev bool) zap.Config {
	if dev {
		return zap.NewDevelopmentConfig()
	}
	cfg := zap.NewProductionConfig()
	cfg.Sampling = nil
	return cfg
}

// NewHandler is an slog.Handler writing to l: a record's level becomes the
// matching zap level, its attributes zap fields, a group a zap namespace
// (opened only once something is written in it, so an empty group writes
// nothing), and its time and caller are the record's own, not this
// package's. A zero record time stays zero on the entry, as
// testing/slogtest requires; slog's own Logger always sets a time.
func NewHandler(l *zap.Logger) slog.Handler {
	return handler{l: l}
}

// handler writes to l. groups are WithGroup's names not opened on l yet:
// they are opened as namespaces by the first WithAttrs, or a record, that
// has a field to put in them.
type handler struct {
	l      *zap.Logger
	groups []string
}

// opened is fields inside h's pending groups, or nil when there are no
// fields, so that an empty group is never written.
func (h handler) opened(fields []zap.Field) []zap.Field {
	if len(fields) == 0 {
		return nil
	}
	out := make([]zap.Field, 0, len(h.groups)+len(fields))
	for _, g := range h.groups {
		out = append(out, zap.Namespace(g))
	}
	return append(out, fields...)
}

// zapLevel is the zap level of an slog level: below Info is Debug, then
// Info, Warn and Error, and above Error is still Error.
func zapLevel(l slog.Level) zapcore.Level {
	switch {
	case l < slog.LevelInfo:
		return zapcore.DebugLevel
	case l < slog.LevelWarn:
		return zapcore.InfoLevel
	case l < slog.LevelError:
		return zapcore.WarnLevel
	}
	return zapcore.ErrorLevel
}

func (h handler) Enabled(_ context.Context, l slog.Level) bool {
	return h.l.Core().Enabled(zapLevel(l))
}

func (h handler) Handle(_ context.Context, r slog.Record) error {
	ce := h.l.Check(zapLevel(r.Level), r.Message)
	if ce == nil {
		return nil
	}
	ce.Time = r.Time
	if r.PC != 0 {
		f, _ := runtime.CallersFrames([]uintptr{r.PC}).Next()
		ce.Caller = zapcore.NewEntryCaller(f.PC, f.File, f.Line, true)
		ce.Caller.Function = f.Function
	}
	fields := make([]zap.Field, 0, r.NumAttrs())
	r.Attrs(func(a slog.Attr) bool {
		fields = appendAttr(fields, a)
		return true
	})
	ce.Write(h.opened(fields)...)
	return nil
}

func (h handler) WithAttrs(as []slog.Attr) slog.Handler {
	fields := make([]zap.Field, 0, len(as))
	for _, a := range as {
		fields = appendAttr(fields, a)
	}
	if len(fields) == 0 {
		return h
	}
	return handler{l: h.l.With(h.opened(fields)...)}
}

func (h handler) WithGroup(name string) slog.Handler {
	if name == "" {
		return h
	}
	return handler{l: h.l, groups: append(h.groups[:len(h.groups):len(h.groups)], name)}
}

// appendAttr appends a's zap field, or its group's fields inline for a
// group with no key. An empty attribute is dropped, as slog drops it.
func appendAttr(fields []zap.Field, a slog.Attr) []zap.Field {
	a.Value = a.Value.Resolve()
	if a.Equal(slog.Attr{}) {
		return fields
	}
	v := a.Value
	switch v.Kind() {
	case slog.KindString:
		return append(fields, zap.String(a.Key, v.String()))
	case slog.KindInt64:
		return append(fields, zap.Int64(a.Key, v.Int64()))
	case slog.KindUint64:
		return append(fields, zap.Uint64(a.Key, v.Uint64()))
	case slog.KindFloat64:
		return append(fields, zap.Float64(a.Key, v.Float64()))
	case slog.KindBool:
		return append(fields, zap.Bool(a.Key, v.Bool()))
	case slog.KindDuration:
		return append(fields, zap.Duration(a.Key, v.Duration()))
	case slog.KindTime:
		return append(fields, zap.Time(a.Key, v.Time()))
	case slog.KindGroup:
		group := v.Group()
		if a.Key == "" {
			for _, g := range group {
				fields = appendAttr(fields, g)
			}
			return fields
		}
		var sub []zap.Field
		for _, g := range group {
			sub = appendAttr(sub, g)
		}
		if len(sub) == 0 {
			return fields
		}
		return append(fields, zap.Object(a.Key, fieldsMarshaler(sub)))
	}
	return append(fields, zap.Any(a.Key, v.Any()))
}

// fieldsMarshaler encodes a group's fields as one zap object.
type fieldsMarshaler []zap.Field

func (fs fieldsMarshaler) MarshalLogObject(enc zapcore.ObjectEncoder) error {
	for _, f := range fs {
		f.AddTo(enc)
	}
	return nil
}
