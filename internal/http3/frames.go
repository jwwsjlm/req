package http3

import (
	"bytes"
	"errors"
	"fmt"
	"io"

	"github.com/quic-go/quic-go"
	"github.com/quic-go/quic-go/http3/qlog"
	"github.com/quic-go/quic-go/qlogwriter"
	"github.com/quic-go/quic-go/quicvarint"
)

var errReservedFrame = errors.New("http3: reserved frame type")

type frameParser struct {
	r         io.Reader
	streamID  quic.StreamID
	closeConn func(quic.ApplicationErrorCode, string) error
	numRead   int
	buf       [1]byte
	data      dataFrame // The stream consumes this length before calling ParseNext again.
}

func (p *frameParser) ReadByte() (byte, error) {
	n, err := io.ReadFull(p.r, p.buf[:])
	p.numRead += n
	return p.buf[0], err
}

func (p *frameParser) logFrame(logger qlogwriter.Recorder, length uint64, kind any) {
	if logger == nil {
		return
	}
	logger.RecordEvent(qlog.FrameParsed{StreamID: p.streamID, Raw: frameSize(p.numRead, length), Frame: qlog.Frame{Frame: kind}})
}

func (p *frameParser) ParseNext(qlogger qlogwriter.Recorder) (_ any, err error) {
	defer func() {
		// Only EOF between complete frames terminates a response successfully.
		if err == io.EOF && p.numRead != 0 {
			err = io.ErrUnexpectedEOF
		}
	}()
	for {
		p.numRead = 0
		t, err := quicvarint.Read(p)
		if err != nil {
			return nil, err
		}
		l, err := quicvarint.Read(p)
		if err != nil {
			return nil, err
		}

		switch t {
		case 0x0: // DATA
			p.logFrame(qlogger, l, qlog.DataFrame{})
			p.data.Length = l
			return &p.data, nil
		case 0x1: // HEADERS
			return &headersFrame{Length: l, headerLen: p.numRead}, nil
		case 0x4:
			return p.parseSettingsFrame(l, qlogger)
		case 0x7:
			return p.parseGoAwayFrame(l, qlogger)
		case 0x2, 0x6, 0x8, 0x9:
			p.logFrame(qlogger, l, qlog.ReservedFrame{Type: t})
			p.closeConn(quic.ApplicationErrorCode(ErrCodeFrameUnexpected), "")
			return nil, fmt.Errorf("%w: %d", errReservedFrame, t)
		case 0x3:
			p.logFrame(qlogger, l, qlog.CancelPushFrame{})
		case 0x5:
			p.logFrame(qlogger, l, qlog.PushPromiseFrame{})
		case 0xd:
			p.logFrame(qlogger, l, qlog.MaxPushIDFrame{})
		default:
			p.logFrame(qlogger, l, qlog.UnknownFrame{Type: t})
		}
		if _, err := io.CopyN(io.Discard, p.r, int64(l)); err != nil {
			return nil, err
		}
	}
}

type dataFrame struct{ Length uint64 }

func (f dataFrame) Append(b []byte) []byte {
	return quicvarint.Append(append(b, 0), f.Length)
}

type headersFrame struct {
	Length    uint64
	headerLen int // number of bytes read for type and length field
}

func (f *headersFrame) Append(b []byte) []byte {
	b = quicvarint.Append(b, 0x1)
	return quicvarint.Append(b, f.Length)
}

const (
	// SETTINGS_MAX_FIELD_SECTION_SIZE
	settingMaxFieldSectionSize = 0x6
	// Extended CONNECT, RFC 9220
	settingExtendedConnect = 0x8
	// HTTP Datagrams, RFC 9297
	settingDatagram = 0x33
)

type settingsFrame struct {
	MaxFieldSectionSize int64 // SETTINGS_MAX_FIELD_SECTION_SIZE, -1 if not set

	Datagram        bool              // HTTP Datagrams, RFC 9297
	ExtendedConnect bool              // Extended CONNECT, RFC 9220
	Other           map[uint64]uint64 // all settings that we don't explicitly recognize
}

func (p *frameParser) parseSettingsFrame(l uint64, qlogger qlogwriter.Recorder) (*settingsFrame, error) {
	if l > 8*(1<<10) {
		return nil, fmt.Errorf("unexpected size for SETTINGS frame: %d", l)
	}
	buf := make([]byte, l)
	if _, err := io.ReadFull(p.r, buf); err != nil {
		return nil, err
	}
	frame := &settingsFrame{MaxFieldSectionSize: -1}
	b := bytes.NewReader(buf)
	var readMaxFieldSectionSize, readDatagram, readExtendedConnect bool
	for b.Len() > 0 {
		id, err := quicvarint.Read(b)
		if err != nil {
			return nil, err
		}
		val, err := quicvarint.Read(b)
		if err != nil {
			return nil, err
		}

		switch id {
		case settingMaxFieldSectionSize:
			if readMaxFieldSectionSize {
				return nil, fmt.Errorf("duplicate setting: %d", id)
			}
			readMaxFieldSectionSize = true
			frame.MaxFieldSectionSize = int64(val)
		case settingExtendedConnect:
			if readExtendedConnect {
				return nil, fmt.Errorf("duplicate setting: %d", id)
			}
			readExtendedConnect = true
			if val != 0 && val != 1 {
				return nil, fmt.Errorf("invalid value for SETTINGS_ENABLE_CONNECT_PROTOCOL: %d", val)
			}
			frame.ExtendedConnect = val == 1
		case settingDatagram:
			if readDatagram {
				return nil, fmt.Errorf("duplicate setting: %d", id)
			}
			readDatagram = true
			if val != 0 && val != 1 {
				return nil, fmt.Errorf("invalid value for SETTINGS_H3_DATAGRAM: %d", val)
			}
			frame.Datagram = val == 1
		default:
			if _, ok := frame.Other[id]; ok {
				return nil, fmt.Errorf("duplicate setting: %d", id)
			}
			if frame.Other == nil {
				frame.Other = make(map[uint64]uint64)
			}
			frame.Other[id] = val
		}
	}
	if qlogger != nil {
		p.logFrame(qlogger, l, frame.qlog(readDatagram, readExtendedConnect))
	}
	return frame, nil
}

func (f settingsFrame) validate() error {
	if f.MaxFieldSectionSize > quicvarint.Max {
		return fmt.Errorf("http3: field section size exceeds QUIC varint limit: %d", f.MaxFieldSectionSize)
	}
	for id, v := range f.Other {
		if id > quicvarint.Max || v > quicvarint.Max {
			return fmt.Errorf("http3: setting exceeds QUIC varint limit: %d=%d", id, v)
		}
		if id == settingMaxFieldSectionSize || id == settingDatagram && f.Datagram || id == settingExtendedConnect && f.ExtendedConnect {
			return fmt.Errorf("http3: duplicate setting: %d", id)
		}
		if (id == settingDatagram || id == settingExtendedConnect) && v > 1 {
			return fmt.Errorf("http3: invalid setting: %d=%d", id, v)
		}
	}
	return nil
}

func (f *settingsFrame) payloadLen() int {
	var l int
	if f.MaxFieldSectionSize >= 0 {
		l += quicvarint.Len(settingMaxFieldSectionSize) + quicvarint.Len(uint64(f.MaxFieldSectionSize))
	}
	for id, val := range f.Other {
		l += quicvarint.Len(id) + quicvarint.Len(val)
	}
	if f.Datagram {
		l += quicvarint.Len(settingDatagram) + quicvarint.Len(1)
	}
	if f.ExtendedConnect {
		l += quicvarint.Len(settingExtendedConnect) + quicvarint.Len(1)
	}
	return l
}

func (f *settingsFrame) Append(b []byte) []byte {
	b = quicvarint.Append(b, 0x4)
	b = quicvarint.Append(b, uint64(f.payloadLen()))
	if f.MaxFieldSectionSize >= 0 {
		b = quicvarint.Append(b, settingMaxFieldSectionSize)
		b = quicvarint.Append(b, uint64(f.MaxFieldSectionSize))
	}
	if f.Datagram {
		b = quicvarint.Append(b, settingDatagram)
		b = quicvarint.Append(b, 1)
	}
	if f.ExtendedConnect {
		b = quicvarint.Append(b, settingExtendedConnect)
		b = quicvarint.Append(b, 1)
	}
	for id, val := range f.Other {
		b = quicvarint.Append(b, id)
		b = quicvarint.Append(b, val)
	}
	return b
}

type goAwayFrame struct {
	StreamID quic.StreamID
}

func (p *frameParser) parseGoAwayFrame(l uint64, qlogger qlogwriter.Recorder) (*goAwayFrame, error) {
	headerLen := p.numRead
	id, err := quicvarint.Read(p)
	if err != nil {
		return nil, err
	}
	if uint64(p.numRead-headerLen) != l {
		return nil, errors.New("GOAWAY frame: inconsistent length")
	}
	p.numRead = headerLen
	streamID := quic.StreamID(id)
	p.logFrame(qlogger, l, qlog.GoAwayFrame{StreamID: streamID})
	return &goAwayFrame{StreamID: streamID}, nil
}
