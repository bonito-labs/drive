package mcp

import (
	"bufio"
	"bytes"
	"encoding/json"
	"io"
	"sync"
	"time"
)

// lastAnswers is how long the end of the input waits for answers under way.
const lastAnswers = 20 * time.Second

// pipe holds back the end of the input until what was asked is answered, as the
// SDK drops the answers that are not out by then. So requests can be piped in.
type pipe struct {
	in  *bufio.Reader
	out io.Writer

	rest []byte // of a line partly read
	mu   sync.Mutex
	open int // requests without an answer
	send sync.Mutex
	idle chan struct{} // gets a value when open falls to 0
}

func newPipe(in io.Reader, out io.Writer) *pipe {
	return &pipe{in: bufio.NewReader(in), out: out, idle: make(chan struct{}, 1)}
}

type envelope struct {
	Version string          `json:"jsonrpc"`
	ID      json.RawMessage `json:"id"`
	Method  string          `json:"method"`
	Result  json.RawMessage `json:"result"`
	Error   json.RawMessage `json:"error"`
}

// message reads one line, which may hold several messages, and reports whether
// the SDK would take it. Others end the session there, and lose the answers
// under way.
func message(line []byte) ([]envelope, bool) {
	if line[0] == '[' {
		var many []envelope
		return many, json.Unmarshal(line, &many) == nil && len(many) > 0
	}
	var e envelope
	err := json.Unmarshal(line, &e)
	return []envelope{e}, err == nil && e.Version == "2.0" && (e.Method != "" || len(e.ID) > 0 && len(e.Result)+len(e.Error) > 0)
}

// count returns how many of the messages are requests, and how many answers.
func count(all []envelope) (requests, answers int) {
	for _, e := range all {
		switch {
		case len(e.ID) == 0 || string(e.ID) == "null":
		case e.Method != "":
			requests++
		default:
			answers++
		}
	}
	return requests, answers
}

func (p *pipe) Read(b []byte) (int, error) {
	if len(p.rest) == 0 {
		line, err := p.line()
		if len(line) == 0 {
			if err == io.EOF {
				p.settle()
			}
			return 0, err
		}
		p.rest = line
	}
	n := copy(b, p.rest)
	p.rest = p.rest[n:]
	return n, nil
}

// line reads one message. One that is too long goes on in parts, for the SDK to
// refuse.
func (p *pipe) line() ([]byte, error) {
	var line []byte
	for {
		part, err := p.in.ReadSlice('\n')
		line = append(line, part...)
		if err == bufio.ErrBufferFull && len(line) <= maxRequest {
			continue
		}
		if err == bufio.ErrBufferFull {
			return line, nil
		}
		text := bytes.TrimSpace(line)
		if len(text) > 0 {
			if all, ok := message(text); ok {
				requests, _ := count(all)
				p.add(requests)
				return line, err
			}
			p.reply(`{"jsonrpc":"2.0","id":null,"error":{"code":-32700,"message":"That line is not a JSON-RPC message."}}` + "\n")
		}
		if err != nil {
			return nil, err
		}
		line = nil
	}
}

func (p *pipe) reply(s string) (int, error) {
	p.send.Lock()
	defer p.send.Unlock()
	return io.WriteString(p.out, s)
}

func (p *pipe) Write(b []byte) (int, error) {
	n, err := p.reply(string(b))
	if all, ok := message(bytes.TrimSpace(b)); ok {
		_, answers := count(all)
		p.add(-answers)
	}
	return n, err
}

func (p *pipe) add(by int) {
	p.mu.Lock()
	defer p.mu.Unlock()
	if p.open += by; p.open <= 0 {
		select {
		case p.idle <- struct{}{}:
		default:
		}
	}
}

func (p *pipe) settle() {
	late := time.After(lastAnswers)
	for {
		p.mu.Lock()
		open := p.open
		p.mu.Unlock()
		if open <= 0 {
			return
		}
		select {
		case <-p.idle:
		case <-late:
			return
		}
	}
}

func (*pipe) Close() error { return nil }
