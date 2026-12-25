package http3

import (
	"bytes"
	"context"
	"reflect"
	"testing"
	"testing/synctest"

	"github.com/quic-go/quic-go/http3/qlog"
	"github.com/quic-go/quic-go/qlogwriter"
)

type settingsRecorder struct {
	frame  qlog.SettingsFrame
	closed bool
}

func (r *settingsRecorder) AddProducer() qlogwriter.Recorder { return r }
func (*settingsRecorder) SupportsSchemas(schema string) bool { return schema == qlog.EventSchema }

func (r *settingsRecorder) RecordEvent(e qlogwriter.Event) {
	r.frame = e.(qlog.FrameParsed).Frame.Frame.(qlog.SettingsFrame)
}

func (r *settingsRecorder) Close() error {
	r.closed = true
	return nil
}

func TestQlogRecorder(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		var trace settingsRecorder
		ctx, cancel := context.WithCancel(t.Context())
		rec := newQlogRecorder(ctx, &trace)
		cancel()
		synctest.Wait()
		if !trace.closed {
			t.Fatal("HTTP/3 qlog producer still open after connection shutdown")
		}
		rec.RecordEvent(qlog.FrameParsed{Frame: qlog.Frame{Frame: qlog.SettingsFrame{MaxFieldSectionSize: 1}}})
		if trace.frame.MaxFieldSectionSize != 0 {
			t.Fatal("event forwarded after qlog producer closed")
		}
	})
}

func TestQlogSettings(t *testing.T) {
	var absent, off, on any = int64(-1), int64(0), int64(1)
	if _, legacy := any(qlog.SettingsFrame{}.Datagram).(*bool); legacy {
		absent, off, on = (*bool)(nil), new(false), new(true)
	}
	for _, tc := range []struct {
		payload           []byte
		datagram, connect any
	}{
		{nil, absent, absent},
		{[]byte{settingDatagram, 0, settingExtendedConnect, 1}, off, on},
		{[]byte{settingDatagram, 1}, on, absent},
		{[]byte{settingExtendedConnect, 0}, absent, off},
	} {
		var rec settingsRecorder
		r := &countingByteReader{Reader: bytes.NewReader(tc.payload)}
		if _, err := parseSettingsFrame(r, uint64(len(tc.payload)), 0, &rec); err != nil {
			t.Fatal(err)
		}
		if !reflect.DeepEqual(rec.frame.Datagram, tc.datagram) || !reflect.DeepEqual(rec.frame.ExtendedConnect, tc.connect) {
			t.Errorf("SETTINGS %x logged as %+v", tc.payload, rec.frame)
		}
	}
}
