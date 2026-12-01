package main

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"os"
	"os/exec"
	"slices"
	"strconv"
	"strings"
	"time"
)

// panel is a racksail dev the harness started.
type panel struct {
	cmd    *exec.Cmd
	base   string
	client *http.Client
	exited chan struct{}
	err    error
	log    *os.File
	// failing are the health checks that failed when the panel first
	// answered.
	failing []string
}

// How long the panel may take to answer at all, and to stop.
const (
	startTimeout = 2 * time.Minute
	stopTimeout  = 30 * time.Second
)

// startPanel starts racksail dev on dataDir, a fresh simulated server when
// fresh is set, appending its output to logPath, and returns once the panel
// answers its health check, with how long that took. An answer that a
// check failed counts, since the panel is serving; the panel keeps which
// checks did.
func startPanel(ctx context.Context, binary, dataDir, logPath string, fresh bool) (*panel, time.Duration, error) {
	addr, err := freeAddress()
	if err != nil {
		return nil, 0, err
	}
	logFile, err := os.OpenFile(logPath, os.O_CREATE|os.O_WRONLY|os.O_APPEND, 0o644)
	if err != nil {
		return nil, 0, err
	}
	args := []string{"dev", "--addr", addr, "--edge-http", "127.0.0.1:0", "--edge-https", "127.0.0.1:0", "--data", dataDir}
	if fresh {
		args = append(args, "--fresh")
	}
	cmd := exec.Command(binary, args...)
	cmd.Env = panelEnv(os.Environ())
	cmd.Stdout, cmd.Stderr = logFile, logFile
	p := &panel{
		cmd: cmd, base: "http://" + addr, log: logFile, exited: make(chan struct{}),
		client: &http.Client{Timeout: time.Minute},
	}
	fmt.Fprintf(logFile, "\n--- %s racksail %s\n", time.Now().Format(time.RFC3339), strings.Join(args, " "))
	started := time.Now()
	if err := cmd.Start(); err != nil {
		logFile.Close()
		return nil, 0, err
	}
	go func() {
		p.err = cmd.Wait()
		close(p.exited)
	}()
	if err := p.waitHealthy(ctx, startTimeout); err != nil {
		p.stop()
		return nil, 0, err
	}
	return p, time.Since(started), nil
}

// panelEnv is the environment the panel runs in: the harness's own,
// without the settings that change how Go's runtime uses memory, so the
// panel is measured as it runs on a server.
func panelEnv(env []string) []string {
	var out []string
	for _, kv := range env {
		name, _, _ := strings.Cut(kv, "=")
		switch name {
		case "GOGC", "GOMEMLIMIT", "GODEBUG":
			continue
		}
		out = append(out, kv)
	}
	return out
}

// freeAddress returns a loopback address with a port nothing listens on.
func freeAddress() (string, error) {
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		return "", err
	}
	defer ln.Close()
	return ln.Addr().String(), nil
}

func (p *panel) pid() int { return p.cmd.Process.Pid }

// waitHealthy waits for the panel's health check to answer with its
// report, whether every check passed or one failed, and keeps the names of
// those that failed.
func (p *panel) waitHealthy(ctx context.Context, timeout time.Duration) error {
	ctx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()
	for {
		req, err := http.NewRequestWithContext(ctx, http.MethodGet, p.base+"/api/v1/health", nil)
		if err != nil {
			return err
		}
		if resp, err := p.client.Do(req); err == nil {
			body, err := io.ReadAll(resp.Body)
			resp.Body.Close()
			if failing, ok := healthReport(resp.StatusCode, body); ok && err == nil {
				p.failing = failing
				return nil
			}
		}
		select {
		case <-p.exited:
			return fmt.Errorf("racksail dev exited before it answered: %v", p.err)
		case <-ctx.Done():
			return fmt.Errorf("racksail dev didn't answer its health check within %s", timeout)
		case <-time.After(20 * time.Millisecond):
		}
	}
}

// healthReport reads the health check's answer: 200 when every check
// passed, 503 with the checks that failed. Anything else isn't the panel's
// report.
func healthReport(status int, body []byte) (failing []string, ok bool) {
	var report struct {
		Status string `json:"status"`
		Checks []struct {
			Name   string `json:"name"`
			Status string `json:"status"`
		} `json:"checks"`
	}
	if status != http.StatusOK && status != http.StatusServiceUnavailable || json.Unmarshal(body, &report) != nil || report.Status == "" {
		return nil, false
	}
	for _, c := range report.Checks {
		if c.Status != "ok" {
			failing = append(failing, c.Name)
		}
	}
	return failing, true
}

// stop asks the panel to shut down, and kills it when it doesn't in time.
func (p *panel) stop() {
	defer p.log.Close()
	select {
	case <-p.exited:
		return
	default:
	}
	p.cmd.Process.Signal(os.Interrupt)
	select {
	case <-p.exited:
	case <-time.After(stopTimeout):
		p.cmd.Process.Kill()
		<-p.exited
	}
}

// call sends a request to the API and returns the answer's status and
// body.
func (p *panel) call(ctx context.Context, method, path string, body any) (int, []byte, error) {
	var r io.Reader
	if body != nil {
		data, err := json.Marshal(body)
		if err != nil {
			return 0, nil, err
		}
		r = bytes.NewReader(data)
	}
	req, err := http.NewRequestWithContext(ctx, method, p.base+path, r)
	if err != nil {
		return 0, nil, err
	}
	if body != nil {
		req.Header.Set("Content-Type", "application/json")
	}
	resp, err := p.client.Do(req)
	if err != nil {
		return 0, nil, err
	}
	defer resp.Body.Close()
	data, err := io.ReadAll(resp.Body)
	return resp.StatusCode, data, err
}

// getJSON reads a JSON answer into v, failing on any status but 200.
func (p *panel) getJSON(ctx context.Context, path string, v any) error {
	status, body, err := p.call(ctx, http.MethodGet, path, nil)
	if err != nil {
		return err
	}
	if status != http.StatusOK {
		return fmt.Errorf("GET %s: %d %s", path, status, snippet(body))
	}
	return json.Unmarshal(body, v)
}

// post sends a JSON body, failing on any status but 2xx.
func (p *panel) post(ctx context.Context, path string, body any) ([]byte, error) {
	status, data, err := p.call(ctx, http.MethodPost, path, body)
	if err != nil {
		return nil, err
	}
	if status < 200 || status > 299 {
		return data, &apiError{Method: http.MethodPost, Path: path, Status: status, Body: data}
	}
	return data, nil
}

// apiError is an answer the harness didn't expect.
type apiError struct {
	Method, Path string
	Status       int
	Body         []byte
}

func (e *apiError) Error() string {
	return fmt.Sprintf("%s %s: %d %s", e.Method, e.Path, e.Status, snippet(e.Body))
}

// code is the problem's code, such as modules.already_on.
func (e *apiError) code() string {
	var p struct {
		Code string `json:"code"`
	}
	json.Unmarshal(e.Body, &p)
	return p.Code
}

func snippet(body []byte) string {
	s := strings.TrimSpace(string(body))
	if len(s) > 400 {
		s = s[:400] + "..."
	}
	return s
}

// busyMetrics are the gauges that say the panel still has work queued or
// running: jobs and the reconcilers.
var busyMetrics = []string{
	"racksail_jobs_queued", "racksail_jobs_running", "racksail_jobs_waiting",
	"racksail_reconcile_queued", "racksail_reconcile_running",
}

// busy adds up the work the metrics say is left.
func busy(metrics io.Reader) (float64, error) {
	values, err := readMetrics(metrics, busyMetrics...)
	if err != nil {
		return 0, err
	}
	var total float64
	for _, v := range values {
		total += v
	}
	return total, nil
}

// readMetrics reads the values of metrics without labels from text in
// Prometheus's format, failing when one of them isn't there.
func readMetrics(text io.Reader, names ...string) (map[string]float64, error) {
	values := map[string]float64{}
	s := bufio.NewScanner(text)
	s.Buffer(make([]byte, 0, 64*1024), 1024*1024)
	for s.Scan() {
		f := strings.Fields(s.Text())
		if len(f) != 2 || !slices.Contains(names, f[0]) {
			continue
		}
		v, err := strconv.ParseFloat(f[1], 64)
		if err != nil {
			return nil, fmt.Errorf("reading %s: %w", f[0], err)
		}
		values[f[0]] = v
	}
	if err := s.Err(); err != nil {
		return nil, err
	}
	for _, name := range names {
		if _, ok := values[name]; !ok {
			return nil, fmt.Errorf("the metrics have no %s", name)
		}
	}
	return values, nil
}

// metric reads a metric without labels from one of the panel's endpoints
// in Prometheus's format.
func (p *panel) metric(ctx context.Context, path, name string) (float64, error) {
	status, body, err := p.call(ctx, http.MethodGet, path, nil)
	if err != nil {
		return 0, err
	}
	if status != http.StatusOK {
		return 0, fmt.Errorf("GET %s: %d %s", path, status, snippet(body))
	}
	values, err := readMetrics(bytes.NewReader(body), name)
	if err != nil {
		return 0, err
	}
	return values[name], nil
}

// recordedMinutes is how many minutes' metrics the monitoring module
// records after the panel starts again before the reads are timed. Its
// series come from what it measures each minute, a rate from the values of
// two, and its checks run every minute, so by then it has the series of
// everything the data has, however many minutes the data took to go in.
const recordedMinutes = 2

// waitRecorded waits, when the monitoring module is on, until it has
// recorded the metrics of n minutes since the panel started, as its count
// of rounds says, and says whether it waited.
func (p *panel) waitRecorded(ctx context.Context, n int) (bool, error) {
	modules, err := p.modules(ctx)
	if err != nil {
		return false, err
	}
	if !onSet(modules)["monitoring"] {
		return false, nil
	}
	// The first round starts with the next minute.
	timeout := time.Duration(n+1) * time.Minute
	ctx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()
	late := fmt.Errorf("the monitoring module didn't record %d minutes' metrics within %s", n, timeout)
	for {
		rounds, err := p.metric(ctx, "/api/v1/monitoring/prometheus", "racksail_monitoring_rounds_total")
		switch {
		case err != nil && ctx.Err() != nil:
			return true, late
		case err != nil:
			return true, err
		case rounds >= float64(n):
			return true, nil
		}
		select {
		case <-ctx.Done():
			return true, late
		case <-p.exited:
			return true, errors.New("racksail dev exited")
		case <-time.After(time.Second):
		}
	}
}

// waitIdle returns once the panel has had no work queued or running for a
// second, or fails after timeout.
func (p *panel) waitIdle(ctx context.Context, timeout time.Duration) error {
	ctx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()
	idleSince := time.Time{}
	for {
		status, body, err := p.call(ctx, http.MethodGet, "/api/v1/metrics", nil)
		if err != nil {
			if ctx.Err() != nil {
				return fmt.Errorf("the panel still had work to do after %s", timeout)
			}
			return err
		}
		if status != http.StatusOK {
			return fmt.Errorf("GET /api/v1/metrics: %d %s", status, snippet(body))
		}
		left, err := busy(bytes.NewReader(body))
		if err != nil {
			return err
		}
		switch {
		case left > 0:
			idleSince = time.Time{}
		case idleSince.IsZero():
			idleSince = time.Now()
		case time.Since(idleSince) >= time.Second:
			return nil
		}
		select {
		case <-ctx.Done():
			return fmt.Errorf("the panel still had work to do after %s", timeout)
		case <-p.exited:
			return errors.New("racksail dev exited")
		case <-time.After(200 * time.Millisecond):
		}
	}
}
