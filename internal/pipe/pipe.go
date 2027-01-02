// Package pipe carries many conversations over one connection: here, a
// container's standard input and output, which is the only way in or out of one
// without a network. image/workspace.py in internal/sandbox is the other end.
//
// Every message is a kind (1 byte), a stream (4) and a length (4), and then that
// many bytes. Each side only sends what the other has room for, so a stream that
// nobody reads doesn't hold up the others. Nothing the other end says is trusted:
// one that doesn't keep to this is hung up on.
package pipe

import (
	"bufio"
	"encoding/binary"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"sync"
	"time"
)

const (
	open  = 1 // JSON: what it's for
	data  = 2
	end   = 3 // no more from this side, and maybe some JSON about how it went
	room  = 4 // how many more bytes may come
	reset = 5 // it's over, and why
	beat  = 6

	piece = 32 << 10
	// Room is how much may be on its way in one stream.
	Room = 256 << 10
	// most streams at once, and most JSON.
	most    = 512
	maxJSON = 512 << 10
)

// Beat is how often each side says it's there. A proxy on the way to Docker
// hangs up on silence. Only tests change it.
var Beat = 30 * time.Second

// ErrClosed is for a pipe that has ended.
var ErrClosed = errors.New("the workspace has stopped")

// Pipe is one end.
type Pipe struct {
	conn io.ReadWriteCloser
	// answer takes the streams that the other end opens.
	answer func(about json.RawMessage, s *Stream)

	write sync.Mutex
	mu    sync.Mutex
	all   map[uint32]*Stream
	next  uint32
	done  chan struct{}
	over  bool
}

// New starts to read from conn. answer is called on its own goroutine.
func New(conn io.ReadWriteCloser, answer func(about json.RawMessage, s *Stream)) *Pipe {
	p := &Pipe{conn: conn, answer: answer, all: map[uint32]*Stream{}, next: 2, done: make(chan struct{})}
	go p.listen()
	go func() {
		for {
			select {
			case <-p.done:
				return
			case <-time.After(Beat):
				p.send(beat, 0, nil)
			}
		}
	}()
	return p
}

// Done is closed once the pipe has ended.
func (p *Pipe) Done() <-chan struct{} { return p.done }

// Close ends it, and every stream with it.
func (p *Pipe) Close() error {
	p.mu.Lock()
	if p.over {
		p.mu.Unlock()
		return nil
	}
	p.over = true
	all := p.all
	p.all = map[uint32]*Stream{}
	close(p.done)
	p.mu.Unlock()
	err := p.conn.Close()
	for _, s := range all {
		s.fail(ErrClosed)
	}
	return err
}

func (p *Pipe) send(kind byte, stream uint32, body []byte) error {
	if len(body) > maxJSON {
		return errors.New("that's too much to say at once")
	}
	message := make([]byte, 9+len(body))
	message[0] = kind
	binary.BigEndian.PutUint32(message[1:], stream)
	binary.BigEndian.PutUint32(message[5:], uint32(len(body)))
	copy(message[9:], body)
	p.write.Lock()
	_, err := p.conn.Write(message)
	p.write.Unlock()
	if err != nil {
		p.Close()
		return ErrClosed
	}
	return nil
}

// Open starts a stream, and says what it's for.
func (p *Pipe) Open(about any) (*Stream, error) {
	said, err := json.Marshal(about)
	if err != nil {
		return nil, err
	}
	p.mu.Lock()
	if p.over {
		p.mu.Unlock()
		return nil, ErrClosed
	}
	s := newStream(p, p.next)
	p.next += 2
	p.all[s.id] = s
	p.mu.Unlock()
	if err := p.send(open, s.id, said); err != nil {
		p.forget(s)
		return nil, err
	}
	return s, nil
}

func (p *Pipe) find(id uint32) *Stream {
	p.mu.Lock()
	defer p.mu.Unlock()
	return p.all[id]
}

func (p *Pipe) forget(s *Stream) {
	p.mu.Lock()
	defer p.mu.Unlock()
	if p.all[s.id] == s {
		delete(p.all, s.id)
	}
}

func (p *Pipe) listen() {
	defer p.Close()
	from := bufio.NewReaderSize(p.conn, 64<<10)
	head := make([]byte, 9)
	for {
		if _, err := io.ReadFull(from, head); err != nil {
			return
		}
		id, size := binary.BigEndian.Uint32(head[1:]), binary.BigEndian.Uint32(head[5:])
		if size > maxJSON {
			return
		}
		body := make([]byte, size)
		if _, err := io.ReadFull(from, body); err != nil {
			return
		}
		switch head[0] {
		case beat:
			continue
		case open:
			p.mu.Lock()
			// Theirs are odd, so the two never pick the same one.
			odd := id%2 == 0 || p.all[id] != nil
			full := len(p.all) >= most
			s := newStream(p, id)
			if !odd && !full && !p.over {
				p.all[id] = s
			}
			p.mu.Unlock()
			if odd {
				return
			}
			if full {
				p.send(reset, id, []byte("too many connections at once"))
				continue
			}
			go p.answer(body, s)
			continue
		}
		s := p.find(id)
		if s == nil {
			continue // it ended here while this was on its way
		}
		switch head[0] {
		case data:
			if !s.take(body) {
				return
			}
		case end:
			s.ended(body)
		case room:
			if len(body) != 4 {
				return
			}
			s.more(int(binary.BigEndian.Uint32(body)))
		case reset:
			p.forget(s)
			s.fail(Refused(body))
		default:
			return
		}
	}
}

// Refused is why the other end ended a stream.
type Refused string

func (r Refused) Error() string { return string(r) }

// Stream is one conversation. It's a net.Conn, so that HTTP can go over it.
type Stream struct {
	pipe *Pipe
	id   uint32

	mu      sync.Mutex
	changed *sync.Cond
	came    []byte
	// theirs says that the other end said all it had to, and last what it added.
	theirs, mine bool
	last         []byte
	err          error
	// left is how much may still be sent, and owed what was read and not said yet.
	left, owed  int
	until, sent deadline
}

type deadline struct {
	at    time.Time
	timer *time.Timer
}

func (d *deadline) past() bool { return !d.at.IsZero() && !time.Now().Before(d.at) }

func newStream(p *Pipe, id uint32) *Stream {
	s := &Stream{pipe: p, id: id, left: Room}
	s.changed = sync.NewCond(&s.mu)
	return s
}

func (s *Stream) take(body []byte) bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.theirs || len(s.came)+s.owed+len(body) > Room {
		return false
	}
	if s.err == nil {
		s.came = append(s.came, body...)
	}
	s.changed.Broadcast()
	return true
}

func (s *Stream) ended(body []byte) {
	s.mu.Lock()
	s.theirs, s.last = true, body
	over := s.mine
	s.changed.Broadcast()
	s.mu.Unlock()
	if over {
		s.pipe.forget(s)
	}
}

func (s *Stream) more(n int) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.left = min(s.left+max(n, 0), Room)
	s.changed.Broadcast()
}

func (s *Stream) fail(err error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.err == nil {
		s.err = err
	}
	s.changed.Broadcast()
}

func (s *Stream) Read(into []byte) (int, error) {
	s.mu.Lock()
	for len(s.came) == 0 {
		switch {
		case s.err != nil:
			defer s.mu.Unlock()
			return 0, s.err
		case s.theirs:
			s.mu.Unlock()
			return 0, io.EOF
		case s.until.past():
			s.mu.Unlock()
			return 0, errLate
		case len(into) == 0:
			s.mu.Unlock()
			return 0, nil
		}
		s.changed.Wait()
	}
	n := copy(into, s.came)
	if s.came = s.came[n:]; len(s.came) == 0 {
		s.came = nil
	}
	s.owed += n
	say := 0
	if s.owed >= Room/4 && !s.theirs {
		say, s.owed = s.owed, 0
	}
	s.mu.Unlock()
	if say > 0 {
		s.pipe.send(room, s.id, binary.BigEndian.AppendUint32(nil, uint32(say)))
	}
	return n, nil
}

func (s *Stream) Write(from []byte) (int, error) {
	done := 0
	for done < len(from) {
		s.mu.Lock()
		for s.left == 0 && s.err == nil && !s.mine && !s.sent.past() {
			s.changed.Wait()
		}
		var err error
		switch {
		case s.err != nil:
			err = s.err
		case s.mine:
			err = net.ErrClosed
		case s.sent.past():
			err = errLate
		}
		n := min(piece, s.left, len(from)-done)
		if err == nil {
			s.left -= n
		}
		s.mu.Unlock()
		if err != nil {
			return done, err
		}
		if err := s.pipe.send(data, s.id, from[done:done+n]); err != nil {
			return done, err
		}
		done += n
	}
	return done, nil
}

// CloseWrite says that nothing more comes from here. The other end can go on.
func (s *Stream) CloseWrite() error {
	s.mu.Lock()
	if s.mine || s.err != nil {
		s.mu.Unlock()
		return nil
	}
	s.mine = true
	over := s.theirs
	s.changed.Broadcast()
	s.mu.Unlock()
	if over {
		s.pipe.forget(s)
	}
	return s.pipe.send(end, s.id, nil)
}

// Refuse ends it, and says why.
func (s *Stream) Refuse(why string) {
	s.mu.Lock()
	over := s.err != nil || s.theirs && s.mine
	s.mu.Unlock()
	s.fail(net.ErrClosed)
	s.pipe.forget(s)
	if !over {
		s.pipe.send(reset, s.id, []byte(why))
	}
}

// Close ends it in both directions.
func (s *Stream) Close() error { s.Refuse(""); return nil }

// Last is what the other end added when it ended, once Read has given io.EOF.
func (s *Stream) Last(into any) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	if !s.theirs {
		return fmt.Errorf("it hasn't ended")
	}
	return json.Unmarshal(s.last, into)
}

type late struct{}

func (late) Error() string   { return "it took too long" }
func (late) Timeout() bool   { return true }
func (late) Temporary() bool { return true }

var errLate net.Error = late{}

func (s *Stream) set(d *deadline, at time.Time) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if d.timer != nil {
		d.timer.Stop()
		d.timer = nil
	}
	d.at = at
	if !at.IsZero() {
		d.timer = time.AfterFunc(time.Until(at), func() { s.mu.Lock(); defer s.mu.Unlock(); s.changed.Broadcast() })
	}
	s.changed.Broadcast()
}

func (s *Stream) SetReadDeadline(at time.Time) error  { s.set(&s.until, at); return nil }
func (s *Stream) SetWriteDeadline(at time.Time) error { s.set(&s.sent, at); return nil }
func (s *Stream) SetDeadline(at time.Time) error {
	s.set(&s.until, at)
	s.set(&s.sent, at)
	return nil
}

type address struct{}

func (address) Network() string { return "workspace" }
func (address) String() string  { return "workspace" }

func (s *Stream) LocalAddr() net.Addr  { return address{} }
func (s *Stream) RemoteAddr() net.Addr { return address{} }
