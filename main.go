// Command yterm shares the terminal session it starts through a yonder relay.
// Browsers see the session rendered by ghostty-web. Viewers are read-only
// unless -write is given, which also requires approving each viewer.
//
//	YONDER_RELAY=https://share.example.com YONDER_TOKEN=... yterm
package main

import (
	"context"
	"embed"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io/fs"
	"net/http"
	"os"
	"os/exec"
	"os/signal"
	"strings"
	"sync"
	"syscall"
	"time"
	"unicode"

	"github.com/coder/websocket"
	"github.com/creack/pty"
	"golang.org/x/term"

	"github.com/vloothuis/yonder"
)

//go:embed web
var webFS embed.FS

func main() {
	relay := flag.String("relay", envOr("YONDER_RELAY", "http://localhost:8787"), "relay URL ($YONDER_RELAY)")
	token := flag.String("token", os.Getenv("YONDER_TOKEN"), "relay token; prefer $YONDER_TOKEN, since viewers can see the command line")
	write := flag.Bool("write", false, "let viewers type (always asks you to approve each viewer)")
	approve := flag.Bool("approve", false, "ask before letting each viewer in")
	clip := flag.Bool("copy", false, "copy the link to the clipboard")
	flag.Parse()
	if err := run(*relay, *token, *write, *approve || *write, *clip); err != nil {
		fmt.Fprintln(os.Stderr, "yterm:", err)
		os.Exit(1)
	}
}

func run(relayURL, token string, writable, approve, clip bool) error {
	stdin := int(os.Stdin.Fd())
	if !term.IsTerminal(stdin) {
		return errors.New("stdin is not a terminal")
	}
	cols, rows, err := term.GetSize(stdin)
	if err != nil {
		return err
	}

	ui := &console{}
	opts := yonder.Options{Relay: relayURL, Token: token}
	if approve {
		opts.Approve = ui.approve
	}
	ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
	l, err := yonder.Listen(ctx, opts)
	cancel()
	if err != nil {
		return err
	}
	defer l.Close()

	shell := envOr("SHELL", "/bin/sh")
	cmd := exec.Command(shell)
	// Viewers watch the shell, so the relay token must not be in its environment.
	cmd.Env = append(childEnv(os.Environ()), "TERM=xterm-256color", "YTERM_URL="+l.Addr().String())
	ptmx, err := pty.StartWithSize(cmd, &pty.Winsize{Cols: uint16(cols), Rows: uint16(rows)})
	if err != nil {
		return err
	}
	defer ptmx.Close()

	h := newHub(cols, rows, writable)
	copied := clip && copyToClipboard(l.URL())
	mode := "view only"
	if writable {
		mode = "viewers can type"
	}
	if approve {
		mode += ", you approve each viewer"
	}
	fmt.Printf("\nyterm: sharing this session (%s)\n  %s\n", mode, l.URL())
	if copied {
		fmt.Println("  (link copied to the clipboard)")
	}
	fmt.Print("  The share ends when this shell exits.\n\n")

	old, err := term.MakeRaw(stdin)
	if err != nil {
		return err
	}
	defer term.Restore(stdin, old)
	ui.rows = rows

	// Web side.
	go http.Serve(l, h.handler(func(b []byte) { ptmx.Write(b) }))
	go func() {
		<-l.Done()
		if errors.Is(l.Err(), yonder.ErrRelayClosed) {
			ui.status("share ended: lost the relay connection")
		}
	}()

	// Resize.
	winch := make(chan os.Signal, 1)
	signal.Notify(winch, syscall.SIGWINCH)
	go func() {
		for range winch {
			c, r, err := term.GetSize(stdin)
			if err != nil {
				continue
			}
			pty.Setsize(ptmx, &pty.Winsize{Cols: uint16(c), Rows: uint16(r)})
			ui.setRows(r)
			h.resize(c, r)
		}
	}()

	// Local input. Keys answer a pending approval prompt instead of reaching the shell.
	go func() {
		buf := make([]byte, 1024)
		for {
			n, err := os.Stdin.Read(buf)
			if err != nil {
				return
			}
			b := buf[:n]
			if ui.answer(b[0]) {
				b = b[1:]
			}
			if len(b) > 0 {
				ptmx.Write(b)
			}
		}
	}()

	// Shell output goes to the local terminal and to every viewer.
	go func() {
		buf := make([]byte, 32*1024)
		for {
			n, err := ptmx.Read(buf)
			if n > 0 {
				ui.write(buf[:n])
				h.output(buf[:n])
			}
			if err != nil {
				return
			}
		}
	}()

	cmd.Wait()
	h.closeAll()
	return nil
}

// console serialises writes to the local terminal and runs approval prompts
// on its bottom line.
type console struct {
	mu      sync.Mutex
	rows    int
	answers chan byte  // the open prompt's answer, or nil
	armed   time.Time  // keys before this belong to the shell
	prompts sync.Mutex // one prompt at a time
}

func (c *console) write(b []byte) {
	c.mu.Lock()
	os.Stdout.Write(b)
	c.mu.Unlock()
}

func (c *console) setRows(r int) {
	c.mu.Lock()
	c.rows = r
	c.mu.Unlock()
}

// answer gives key to the open prompt and reports whether it took it. Each
// prompt takes one key, so a key can never answer a later prompt. Keys in the
// first moment after a prompt appears go to the shell, since they were typed
// before it was seen.
func (c *console) answer(key byte) bool {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.answers == nil || time.Now().Before(c.armed) {
		return false
	}
	c.answers <- key // buffered, and only sent to once
	c.answers = nil
	return true
}

// bottomLine shows msg in reverse video on the last row without moving the cursor.
func (c *console) bottomLine(msg string) {
	c.mu.Lock()
	fmt.Fprintf(os.Stdout, "\x1b7\x1b[%d;1H\x1b[7m %s \x1b[0m\x1b[K\x1b8", c.rows, msg)
	c.mu.Unlock()
}

func (c *console) clearBottom() {
	c.mu.Lock()
	fmt.Fprintf(os.Stdout, "\x1b7\x1b[%d;1H\x1b[K\x1b8", c.rows)
	c.mu.Unlock()
}

func (c *console) status(msg string) {
	c.bottomLine("yterm: " + msg)
}

func (c *console) approve(ctx context.Context, v yonder.Visitor) bool {
	c.prompts.Lock()
	defer c.prompts.Unlock()
	if ctx.Err() != nil {
		return false
	}
	answers := make(chan byte, 1)
	c.mu.Lock()
	c.answers = answers
	c.armed = time.Now().Add(300 * time.Millisecond)
	c.mu.Unlock()
	defer func() {
		c.mu.Lock()
		c.answers = nil
		c.mu.Unlock()
		c.clearBottom()
	}()
	// The address comes first; the browser name is quoted and labelled, so it
	// cannot pass for part of the prompt.
	c.bottomLine(fmt.Sprintf("yterm: let %s in? [y/N]  UA: %q", clean(v.RemoteAddr, 45), clean(v.UserAgent, 60)))
	select {
	case k := <-answers:
		return k == 'y' || k == 'Y'
	case <-ctx.Done():
		return false
	}
}

// clean removes control and format characters (such as bidi overrides) so
// visitor data cannot inject terminal escapes or reorder the prompt.
func clean(s string, max int) string {
	s = strings.Map(func(r rune) rune {
		if unicode.IsControl(r) || unicode.In(r, unicode.Cf, unicode.Zl, unicode.Zp) || r == unicode.ReplacementChar {
			return -1
		}
		return r
	}, s)
	if r := []rune(s); len(r) > max {
		s = string(r[:max-1]) + "…"
	}
	return s
}

// hub fans shell output out to browser viewers.
type hub struct {
	mu       sync.Mutex
	cols     int
	rows     int
	writable bool
	history  []byte
	viewers  map[*viewer]bool
}

type viewer struct {
	out  chan wsMsg
	done chan struct{}
	once sync.Once
}

type wsMsg struct {
	typ  websocket.MessageType
	data []byte
}

const historyMax = 256 << 10

func newHub(cols, rows int, writable bool) *hub {
	return &hub{cols: cols, rows: rows, writable: writable, viewers: map[*viewer]bool{}}
}

func (h *hub) output(b []byte) {
	data := append([]byte(nil), b...)
	h.mu.Lock()
	defer h.mu.Unlock()
	h.history = append(h.history, data...)
	if over := len(h.history) - historyMax; over > 0 {
		h.history = append([]byte(nil), h.history[over:]...)
	}
	for v := range h.viewers {
		h.send(v, wsMsg{websocket.MessageBinary, data})
	}
}

func (h *hub) resize(cols, rows int) {
	h.mu.Lock()
	defer h.mu.Unlock()
	h.cols, h.rows = cols, rows
	msg := sizeMsg(cols, rows)
	for v := range h.viewers {
		h.send(v, msg)
	}
}

// send queues a message; a viewer that cannot keep up is dropped. Callers hold h.mu.
func (h *hub) send(v *viewer, m wsMsg) {
	select {
	case v.out <- m:
	default:
		delete(h.viewers, v)
		v.once.Do(func() { close(v.done) })
	}
}

func (h *hub) closeAll() {
	h.mu.Lock()
	defer h.mu.Unlock()
	for v := range h.viewers {
		delete(h.viewers, v)
		v.once.Do(func() { close(v.done) })
	}
}

func sizeMsg(cols, rows int) wsMsg {
	b, _ := json.Marshal(map[string]any{"type": "size", "cols": cols, "rows": rows})
	return wsMsg{websocket.MessageText, b}
}

func (h *hub) handler(input func([]byte)) http.Handler {
	sub, _ := fs.Sub(webFS, "web")
	mux := http.NewServeMux()
	mux.Handle("/", http.FileServerFS(sub))
	mux.HandleFunc("/ws", func(w http.ResponseWriter, r *http.Request) {
		c, err := websocket.Accept(w, r, nil) // default check: Origin must match Host
		if err != nil {
			return
		}
		c.SetReadLimit(64 << 10)
		ctx := r.Context()
		v := &viewer{out: make(chan wsMsg, 512), done: make(chan struct{})}

		mode, _ := json.Marshal(map[string]any{"type": "mode", "readOnly": !h.writable})
		h.mu.Lock()
		v.out <- wsMsg{websocket.MessageText, mode}
		v.out <- sizeMsg(h.cols, h.rows)
		v.out <- wsMsg{websocket.MessageBinary, append([]byte("\x1bc"), h.history...)}
		h.viewers[v] = true
		h.mu.Unlock()

		go func() {
			for {
				typ, b, err := c.Read(ctx)
				if err != nil {
					v.once.Do(func() { close(v.done) })
					return
				}
				if h.writable && typ == websocket.MessageBinary {
					input(b)
				}
			}
		}()
		defer func() {
			h.mu.Lock()
			delete(h.viewers, v)
			h.mu.Unlock()
			c.Close(websocket.StatusNormalClosure, "session ended")
		}()
		for {
			select {
			case m := <-v.out:
				wctx, cancel := context.WithTimeout(ctx, 10*time.Second)
				err := c.Write(wctx, m.typ, m.data)
				cancel()
				if err != nil {
					return
				}
			case <-v.done:
				return
			}
		}
	})
	return mux
}

func copyToClipboard(s string) bool {
	path, err := exec.LookPath("pbcopy")
	if err != nil {
		return false
	}
	cmd := exec.Command(path)
	cmd.Stdin = strings.NewReader(s)
	return cmd.Run() == nil
}

func envOr(k, def string) string {
	if v := os.Getenv(k); v != "" {
		return v
	}
	return def
}

// childEnv drops the relay token from env.
func childEnv(env []string) []string {
	out := env[:0:0]
	for _, kv := range env {
		if !strings.HasPrefix(kv, "YONDER_TOKEN=") {
			out = append(out, kv)
		}
	}
	return out
}
