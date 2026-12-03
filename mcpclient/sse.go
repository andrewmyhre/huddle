package mcpclient

import (
	"bufio"
	"io"
	"strings"
)

// sseEvent is one server-sent event.
type sseEvent struct {
	Name string
	Data string
}

// sseReader reads server-sent events. maxEvent bounds one event's data, so a
// long-lived stream is bounded per event rather than in total.
type sseReader struct {
	sc       *bufio.Reader
	maxEvent int64
}

func newSSEReader(r io.Reader, maxEvent int64) *sseReader {
	return &sseReader{sc: bufio.NewReaderSize(r, 32*1024), maxEvent: maxEvent}
}

// next returns the next event, io.EOF at the end of the stream, and
// ErrTooLarge for an event over the limit. An event with no data lines is
// skipped.
func (s *sseReader) next() (sseEvent, error) {
	var ev sseEvent
	var data []string
	var size int64
	have := false
	for {
		line, err := s.sc.ReadString('\n')
		size += int64(len(line))
		if size > s.maxEvent+1024 {
			return sseEvent{}, ErrTooLarge
		}
		if err != nil && line == "" {
			if have && len(data) > 0 && err == io.EOF {
				ev.Data = strings.Join(data, "\n")
				return ev, nil
			}
			return sseEvent{}, err
		}
		line = strings.TrimRight(line, "\r\n")
		switch {
		case line == "":
			if have && len(data) > 0 {
				ev.Data = strings.Join(data, "\n")
				return ev, nil
			}
			ev, data, have, size = sseEvent{}, nil, false, 0
		case strings.HasPrefix(line, ":"):
			// a comment: keep-alive
		default:
			field, value, _ := strings.Cut(line, ":")
			value = strings.TrimPrefix(value, " ")
			switch field {
			case "event":
				ev.Name, have = value, true
			case "data":
				data, have = append(data, value), true
			}
		}
	}
}
