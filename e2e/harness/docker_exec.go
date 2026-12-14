package harness

import (
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"strings"
	"time"
)

// execRun is one exec: the container it runs in and its command. The fake
// runs one command, cat of a file in a named volume (VolumeFile), which is
// how the app reads a tunnel's ready file. Any other command exits 127.
type execRun struct {
	container string
	cmd       []string
	exitCode  int
	done      bool
}

// execCreate answers POST /containers/<id>/exec.
func (d *Docker) execCreate(w http.ResponseWriter, r *http.Request, id string) {
	var body struct{ Cmd []string }
	if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]string{"message": "fake daemon: unreadable exec body"})
		return
	}
	d.mu.Lock()
	defer d.mu.Unlock()
	c := d.find(id)
	if c == nil {
		writeJSON(w, http.StatusNotFound, map[string]string{"message": "No such container: " + id})
		return
	}
	if c.State != "running" {
		writeJSON(w, http.StatusConflict, map[string]string{"message": "container " + c.ID + " is not running"})
		return
	}
	if d.execs == nil {
		d.execs = map[string]*execRun{}
	}
	d.nextID++
	execID := fmt.Sprintf("exec%09d", d.nextID)
	d.execs[execID] = &execRun{container: c.Name, cmd: body.Cmd}
	writeJSON(w, http.StatusCreated, map[string]string{"Id": execID})
}

// exec answers POST /exec/<id>/start, through a hijacked connection as Docker
// does, and GET /exec/<id>/json.
func (d *Docker) exec(w http.ResponseWriter, r *http.Request, rest string) {
	id, action, _ := strings.Cut(rest, "/")
	d.mu.Lock()
	run := d.execs[id]
	d.mu.Unlock()
	if run == nil {
		writeJSON(w, http.StatusNotFound, map[string]string{"message": "No such exec instance: " + id})
		return
	}
	switch {
	case action == "json" && r.Method == http.MethodGet:
		d.mu.Lock()
		answer := map[string]any{"ID": id, "Running": !run.done, "ExitCode": run.exitCode}
		d.mu.Unlock()
		writeJSON(w, http.StatusOK, answer)
	case action == "start" && r.Method == http.MethodPost:
		out, stream, code := d.runExec(run)
		// Read the request to its end first: closing a connection with unread
		// bytes resets it, and the client would lose the output.
		_, _ = io.Copy(io.Discard, r.Body)
		hj, ok := w.(http.Hijacker)
		if !ok {
			writeJSON(w, http.StatusInternalServerError, map[string]string{"message": "fake daemon: cannot hijack"})
			return
		}
		conn, buf, err := hj.Hijack()
		if err != nil {
			return
		}
		defer conn.Close()
		_, _ = buf.WriteString("HTTP/1.1 101 UPGRADED\r\nContent-Type: application/vnd.docker.multiplexed-stream\r\nConnection: Upgrade\r\nUpgrade: tcp\r\n\r\n")
		frame := logFrame(out)
		frame[0] = stream
		_, _ = buf.Write(frame)
		_ = buf.Flush()
		d.mu.Lock()
		run.exitCode, run.done = code, true
		d.mu.Unlock()
		// End the stream, as the process ending does, and let the client close.
		if cw, ok := conn.(interface{ CloseWrite() error }); ok {
			_ = cw.CloseWrite()
		}
		_ = conn.SetReadDeadline(time.Now().Add(2 * time.Second))
		_, _ = io.Copy(io.Discard, conn)
	default:
		writeJSON(w, http.StatusNotFound, map[string]string{"message": "fake daemon: no exec route " + rest})
	}
}

// runExec runs the one command the fake knows: its output, the stream it
// goes to (1 stdout, 2 stderr) and its exit code.
func (d *Docker) runExec(run *execRun) (string, byte, int) {
	d.mu.Lock()
	defer d.mu.Unlock()
	if len(run.cmd) != 2 || run.cmd[0] != "cat" {
		return "fake daemon: exec runs only cat <file>\n", 2, 127
	}
	c := d.find(run.container)
	if c == nil {
		return "no container\n", 2, 1
	}
	if volume, rel, ok := c.volumeAt(run.cmd[1]); ok {
		if f, found := d.volumeFiles[volume][rel]; found {
			return string(f.Data), 1, 0
		}
	}
	if f, found := d.imageFiles[c.Image][run.cmd[1]]; found {
		return string(f.Data), 1, 0
	}
	return "cat: " + run.cmd[1] + ": No such file or directory\n", 2, 1
}
