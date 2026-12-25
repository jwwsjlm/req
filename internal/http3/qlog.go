package http3

import (
	"context"
	"maps"
	"sync"

	"github.com/quic-go/quic-go"
	"github.com/quic-go/quic-go/http3/qlog"
	"github.com/quic-go/quic-go/qlogwriter"

	"github.com/quic-go/qpack"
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

func maybeQlogInvalidHeadersFrame(qlogger qlogwriter.Recorder, streamID quic.StreamID, l uint64) {
	if qlogger != nil {
		qlogger.RecordEvent(qlog.FrameParsed{
			StreamID: streamID,
			Raw:      qlog.RawInfo{PayloadLength: int(l)},
			Frame:    qlog.Frame{Frame: qlog.HeadersFrame{}},
		})
	}
}

func qlogParsedHeadersFrame(qlogger qlogwriter.Recorder, streamID quic.StreamID, hf *headersFrame, hfs []qpack.HeaderField) {
	headerFields := make([]qlog.HeaderField, len(hfs))
	for i, hf := range hfs {
		headerFields[i] = qlog.HeaderField{
			Name:  hf.Name,
			Value: hf.Value,
		}
	}
	qlogger.RecordEvent(qlog.FrameParsed{
		StreamID: streamID,
		Raw: qlog.RawInfo{
			Length:        int(hf.Length) + hf.headerLen,
			PayloadLength: int(hf.Length),
		},
		Frame: qlog.Frame{Frame: qlog.HeadersFrame{
			HeaderFields: headerFields,
		}},
	})
}

func qlogCreatedHeadersFrame(qlogger qlogwriter.Recorder, streamID quic.StreamID, length, payloadLength int, hfs []qlog.HeaderField) {
	headerFields := make([]qlog.HeaderField, len(hfs))
	for i, hf := range hfs {
		headerFields[i] = qlog.HeaderField{
			Name:  hf.Name,
			Value: hf.Value,
		}
	}
	qlogger.RecordEvent(qlog.FrameCreated{
		StreamID: streamID,
		Raw:      qlog.RawInfo{Length: length, PayloadLength: payloadLength},
		Frame: qlog.Frame{Frame: qlog.HeadersFrame{
			HeaderFields: headerFields,
		}},
	})
}
