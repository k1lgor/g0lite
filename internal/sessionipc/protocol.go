package sessionipc

import (
	"bufio"
	"bytes"
	"encoding/json"
	"fmt"
	"io"
	"sync"

	"github.com/k1lgor/g0lite/internal/jsonv"
)

// ReadMessage reads one JSON object line from r, enforcing Limit. The line
// may end in EOF without a newline; a following call returns io.EOF.
func ReadMessage(r *bufio.Reader) (Message, error) {
	var line []byte
	for {
		frag, err := r.ReadSlice('\n')
		if len(frag) > 0 {
			// One newline is allowed past Limit.
			if len(line)+len(frag) > Limit+1 {
				return nil, ErrTooLarge
			}
			line = append(line, frag...)
		}
		if err == bufio.ErrBufferFull {
			if len(line) > Limit {
				return nil, ErrTooLarge
			}
			continue
		}
		if err != nil {
			if err == io.EOF && len(line) > 0 {
				break
			}
			return nil, err
		}
		break
	}
	if n := len(line); n > 0 && line[n-1] == '\n' {
		line = line[:n-1]
	}
	if len(line) > Limit {
		return nil, ErrTooLarge
	}
	if len(bytes.TrimSpace(line)) == 0 {
		return nil, fmt.Errorf("%w: empty line", ErrInvalidMessage)
	}
	dec := json.NewDecoder(bytes.NewReader(line))
	dec.UseNumber()
	var v any
	if err := dec.Decode(&v); err != nil {
		return nil, fmt.Errorf("%w: %v", ErrInvalidMessage, err)
	}
	var extra any
	if err := dec.Decode(&extra); err != io.EOF {
		return nil, fmt.Errorf("%w: more than one JSON value", ErrInvalidMessage)
	}
	obj, ok := v.(map[string]any)
	if !ok {
		return nil, fmt.Errorf("%w: expected a JSON object", ErrInvalidMessage)
	}
	return obj, nil
}

// WriteMessage writes m as one JSON line without HTML escaping. Messages
// larger than Limit are rejected. Concurrent calls need external
// serialization; use NewReply.
func WriteMessage(w io.Writer, m Message) error {
	if m == nil {
		m = Message{}
	}
	data, err := jsonv.Marshal(m)
	if err != nil {
		return err
	}
	if len(data) > Limit {
		return ErrTooLarge
	}
	data = append(data, '\n')
	for len(data) > 0 {
		n, err := w.Write(data)
		if err != nil {
			return err
		}
		if n <= 0 {
			return io.ErrShortWrite
		}
		data = data[n:]
	}
	return nil
}

// NewReply returns a reply function that serializes WriteMessage calls on
// conn, safe for concurrent use by handlers of one connection.
func NewReply(conn Conn) func(Message) error {
	var mu sync.Mutex
	return func(m Message) error {
		mu.Lock()
		defer mu.Unlock()
		return WriteMessage(conn, m)
	}
}
