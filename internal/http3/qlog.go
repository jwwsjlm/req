package http3

import (
	"context"
	"maps"
	"math"
	"sync"

	"github.com/quic-go/quic-go"
	"github.com/quic-go/quic-go/http3/qlog"
	"github.com/quic-go/quic-go/qlogwriter"
)

// Streams may still be logging when the QUIC connection closes.
type qlogRecorder struct {
	mu  sync.RWMutex
	rec qlogwriter.Recorder
}

func newQlogRecorder(ctx context.Context, trace qlogwriter.Trace) qlogwriter.Recorder {
	if trace == nil {
		return nil
	}
	// Older quic-go traces opt in to HTTP/3 events explicitly.
	if schemas, ok := trace.(interface{ SupportsSchemas(string) bool }); ok && !schemas.SupportsSchemas(qlog.EventSchema) {
		return nil
	}
	rec := trace.AddProducer()
	if rec == nil {
		return nil
	}
	r := &qlogRecorder{rec: rec}
	context.AfterFunc(ctx, func() { r.Close() })
	return r
}

func (r *qlogRecorder) RecordEvent(e qlogwriter.Event) {
	r.mu.RLock()
	defer r.mu.RUnlock()
	if r.rec != nil {
		r.rec.RecordEvent(e)
	}
}

func (r *qlogRecorder) Close() error {
	r.mu.Lock()
	rec := r.rec
	r.rec = nil
	r.mu.Unlock()
	if rec != nil {
		return rec.Close()
	}
	return nil
}

func (f *settingsFrame) qlog(hasDatagram, hasExtendedConnect bool) qlog.SettingsFrame {
	sf := qlog.SettingsFrame{MaxFieldSectionSize: f.MaxFieldSectionSize, Other: maps.Clone(f.Other)}
	setQlogFlag(&sf.Datagram, hasDatagram, f.Datagram)
	setQlogFlag(&sf.ExtendedConnect, hasExtendedConnect, f.ExtendedConnect)
	return sf
}

// quic-go represents absent SETTINGS flags as nil in v0.64.1 and -1 in v0.67.0.
func setQlogFlag[T *bool | int64](dst *T, present, enabled bool) {
	switch v := any(dst).(type) {
	case **bool:
		if present {
			*v = &enabled
		}
	case *int64:
		if !present {
			*v = -1
		} else if enabled {
			*v = 1
		}
	}
}

func frameSize(header int, payload uint64) qlog.RawInfo {
	if payload <= uint64(math.MaxInt-header) {
		return qlog.RawInfo{Length: header + int(payload), PayloadLength: int(payload)}
	}
	// On 32-bit systems an unrepresentable length is omitted (0 in v0.64, -1 in v0.67).
	var omitted qlog.RawInfo
	if omitted.HasValues() {
		omitted.Length, omitted.PayloadLength = -1, -1
	}
	return omitted
}

func qlogParsedHeadersFrame(qlogger qlogwriter.Recorder, streamID quic.StreamID, hf *headersFrame, fields []qlog.HeaderField) {
	if qlogger == nil {
		return
	}
	qlogger.RecordEvent(qlog.FrameParsed{
		StreamID: streamID,
		Raw:      frameSize(hf.headerLen, hf.Length),
		Frame:    qlog.Frame{Frame: qlog.HeadersFrame{HeaderFields: fields}},
	})
}
