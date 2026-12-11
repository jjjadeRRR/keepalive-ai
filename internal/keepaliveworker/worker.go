package keepaliveworker

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net/http"
	"strings"
	"time"
	"unicode/utf8"
)

type Runner interface {
	Run(context.Context, Task) (string, error)
}
type Worker struct {
	config Config
	client *client
	runner Runner
	log    io.Writer
}

func New(config Config, runner Runner, log io.Writer) (*Worker, error) {
	if err := config.Validate(); err != nil {
		return nil, err
	}
	if runner == nil {
		runner = &DockerRunner{Config: config}
	}
	if log == nil {
		log = io.Discard
	}
	return &Worker{config: config, runner: runner, log: log, client: &client{config: config, http: &http.Client{
		// A redirect must not deliver task or worker credentials to another origin.
		CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse },
	}}}, nil
}

func (w *Worker) Run(ctx context.Context) error {
	fmt.Fprintf(w.log, "Codex worker connected; waiting for tasks (model=%s, reasoning=%s).\n", w.config.Model, w.config.Reasoning)
	backoff := w.config.BackoffMin
	var lastHeartbeat time.Time
	for ctx.Err() == nil {
		if time.Since(lastHeartbeat) >= w.config.HeartbeatInterval {
			_, err := w.client.heartbeat(ctx, 0)
			if err != nil {
				if fatalAuth(err) {
					return errors.New("worker token was rejected or revoked")
				}
				w.logError("Heartbeat failed; reconnecting", err)
				if !wait(ctx, retryDelay(err, backoff)) {
					break
				}
				backoff = nextBackoff(backoff, w.config.BackoffMax)
				continue
			}
			lastHeartbeat = time.Now()
		}
		var response struct {
			Task *Task `json:"task"`
		}
		err := w.client.post(ctx, "/worker/claim", map[string]string{"provider": w.config.Provider, "name": w.config.Name, "model": w.config.Model, "reasoning": w.config.Reasoning}, &response)
		if err != nil {
			if fatalAuth(err) {
				return errors.New("worker token was rejected or revoked")
			}
			w.logError("Claim failed; reconnecting", err)
			if !wait(ctx, retryDelay(err, backoff)) {
				break
			}
			backoff = nextBackoff(backoff, w.config.BackoffMax)
			continue
		}
		backoff = w.config.BackoffMin
		if response.Task == nil {
			if !wait(ctx, w.config.PollInterval) {
				break
			}
			continue
		}
		task := *response.Task
		if task.ID == 0 || task.Token == "" || len(task.Token) > 4096 || hasControl(task.Token) || len(task.Prompt) > 128*1024 || task.Prompt == "" {
			return errors.New("server returned an invalid task lease")
		}
		fmt.Fprintf(w.log, "Starting task %d in an isolated Codex container.\n", task.ID)
		result, runErr := w.execute(ctx, task)
		if ctx.Err() != nil {
			break
		}
		completion := Completion{TaskID: task.ID, Token: task.Token, Result: safeText(result, 32768, w.config.Token, task.Token)}
		if runErr != nil {
			completion.Error = safeText(runErr.Error(), 2048, w.config.Token, task.Token)
		}
		if err := w.complete(ctx, completion); err != nil {
			if fatalAuth(err) {
				return errors.New("worker token was rejected or revoked")
			}
			w.logError("Task completion could not be accepted; server will recover its lease", err)
		} else {
			fmt.Fprintf(w.log, "Task %d finished; independent server verification follows.\n", task.ID)
		}
		lastHeartbeat = time.Time{}
		// Prevent malformed or immediately failing tasks from creating a rapid loop.
		if !wait(ctx, w.config.PollInterval) {
			break
		}
	}
	return nil
}

func (w *Worker) execute(ctx context.Context, task Task) (string, error) {
	timeout := w.config.TaskTimeout
	if task.TimeoutSeconds > 0 && task.TimeoutSeconds < int(timeout/time.Second) {
		timeout = time.Duration(task.TimeoutSeconds) * time.Second
	}
	taskCtx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()
	if stop, err := w.client.heartbeat(taskCtx, task.ID); err != nil {
		return "", err
	} else if stop {
		return "", errors.New("task cancelled by server before execution")
	}
	type result struct {
		text string
		err  error
	}
	done := make(chan result, 1)
	go func() { text, err := w.runner.Run(taskCtx, task); done <- result{text, err} }()
	ticker := time.NewTicker(w.config.HeartbeatInterval)
	defer ticker.Stop()
	failures := 0
	var stopReason error
	for {
		select {
		case r := <-done:
			if stopReason != nil {
				return r.text, stopReason
			}
			if taskCtx.Err() != nil {
				return r.text, taskCtx.Err()
			}
			return r.text, r.err
		case <-taskCtx.Done():
			// Runner owns the container and must finish its cleanup before this lease
			// is released. Cancelling AI cannot undo an already accepted remote action.
			r := <-done
			if stopReason != nil {
				return r.text, stopReason
			}
			return r.text, taskCtx.Err()
		case <-ticker.C:
			stop, err := w.client.heartbeat(taskCtx, task.ID)
			if err != nil {
				failures++
				if fatalAuth(err) || failures >= 2 {
					stopReason = errors.New("task cancelled after losing its server lease heartbeat")
					cancel()
				}
			} else {
				failures = 0
				if stop {
					stopReason = errors.New("task cancelled by server; accepted remote operations may still finish")
					cancel()
				}
			}
		}
	}
}

func (w *Worker) complete(ctx context.Context, completion Completion) error {
	delay := w.config.BackoffMin
	var err error
	for attempt := 0; attempt < 5 && ctx.Err() == nil; attempt++ {
		err = w.client.post(ctx, "/worker/complete", completion, nil)
		if err == nil {
			return nil
		}
		var api *apiError
		if errors.As(err, &api) && api.status >= 400 && api.status < 500 && api.status != 429 {
			return err
		}
		if attempt == 4 || !wait(ctx, retryDelay(err, delay)) {
			break
		}
		stop, heartbeatErr := w.client.heartbeat(ctx, completion.TaskID)
		if heartbeatErr != nil {
			if fatalAuth(heartbeatErr) {
				return heartbeatErr
			}
		} else if stop {
			return errors.New("task lease cancelled before completion was accepted")
		}
		delay = nextBackoff(delay, w.config.BackoffMax)
	}
	return err
}

func (w *Worker) logError(message string, err error) {
	fmt.Fprintf(w.log, "%s: %s.\n", message, safeText(err.Error(), 512, w.config.Token))
}
func fatalAuth(err error) bool {
	var api *apiError
	return errors.As(err, &api) && api.authentication()
}
func retryDelay(err error, fallback time.Duration) time.Duration {
	var api *apiError
	if errors.As(err, &api) && api.retryAfter > fallback {
		return api.retryAfter
	}
	return fallback
}
func nextBackoff(delay, max time.Duration) time.Duration {
	if delay > max/2 {
		return max
	}
	return delay * 2
}
func wait(ctx context.Context, d time.Duration) bool {
	timer := time.NewTimer(d)
	defer timer.Stop()
	select {
	case <-ctx.Done():
		return false
	case <-timer.C:
		return true
	}
}
func safeText(value string, limit int, secrets ...string) string {
	for _, secret := range secrets {
		if secret != "" {
			value = strings.ReplaceAll(value, secret, "[redacted]")
		}
	}
	value = strings.ToValidUTF8(value, "")
	if len(value) <= limit {
		return value
	}
	const suffix = "\n[truncated]"
	value = value[:limit-len(suffix)]
	for !utf8.ValidString(value) {
		value = value[:len(value)-1]
	}
	return value + suffix
}
