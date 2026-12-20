package docker

import (
	"bytes"
	"encoding/binary"
	"testing"
)

func frame(stream byte, s string) []byte {
	h := make([]byte, 8)
	h[0] = stream
	binary.BigEndian.PutUint32(h[4:], uint32(len(s)))
	return append(h, s...)
}

func TestDemux(t *testing.T) {
	var b bytes.Buffer
	b.Write(frame(1, "out line\n"))
	b.Write(frame(2, "err line\n"))
	got, err := demux(&b)
	if err != nil || got != "out line\nerr line\n" {
		t.Fatalf("got %q, %v", got, err)
	}
}

func TestDemuxRawTTY(t *testing.T) {
	got, _ := demux(bytes.NewBufferString("plain tty output\nsecond line\n"))
	if got != "plain tty output\nsecond line\n" {
		t.Fatalf("got %q", got)
	}
}
