package keepaliveworker

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"strconv"
	"time"
)

type Task struct {
	ID             uint64 `json:"id"`
	IncidentUUID   string `json:"incident_uuid"`
	Prompt         string `json:"prompt"`
	Token          string `json:"token"`
	TimeoutSeconds int    `json:"timeout_seconds"`
}

type Completion struct {
	TaskID uint64 `json:"task_id"`
	Token  string `json:"token"`
	Result string `json:"result"`
	Error  string `json:"error"`
}

type apiError struct {
	status     int
	retryAfter time.Duration
}

func (e *apiError) Error() string { return fmt.Sprintf("KEEPALIVE API returned HTTP %d", e.status) }
func (e *apiError) authentication() bool {
	return e.status == http.StatusUnauthorized || e.status == http.StatusForbidden
}

type client struct {
	config Config
	http   *http.Client
}

func (c *client) post(ctx context.Context, route string, payload, response any) error {
	body, err := json.Marshal(payload)
	if err != nil {
		return errors.New("cannot encode worker request")
	}
	requestCtx, cancel := context.WithTimeout(ctx, c.config.RequestTimeout)
	defer cancel()
	req, err := http.NewRequestWithContext(requestCtx, http.MethodPost, endpoint(c.config.Server, route), bytes.NewReader(body))
	if err != nil {
		return errors.New("cannot construct worker request")
	}
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Accept", "application/json")
	req.Header.Set("Authorization", "Bearer "+c.config.Token)
	res, err := c.http.Do(req)
	if err != nil {
		return errors.New("KEEPALIVE API request failed (connection or timeout)")
	}
	defer res.Body.Close()
	if res.StatusCode < 200 || res.StatusCode >= 300 {
		// Never echo an untrusted response: it may contain a prompt or credentials.
		io.Copy(io.Discard, io.LimitReader(res.Body, 4096))
		return &apiError{status: res.StatusCode, retryAfter: parseRetryAfter(res.Header.Get("Retry-After"))}
	}
	if response == nil {
		_, err = io.Copy(io.Discard, io.LimitReader(res.Body, 4096))
		return err
	}
	data, err := io.ReadAll(io.LimitReader(res.Body, 256*1024+1))
	if err != nil || len(data) > 256*1024 {
		return errors.New("KEEPALIVE API response is unavailable or too large")
	}
	if err := json.Unmarshal(data, response); err != nil {
		return errors.New("KEEPALIVE API returned invalid JSON")
	}
	return nil
}

func parseRetryAfter(value string) time.Duration {
	if seconds, err := strconv.Atoi(value); err == nil && seconds > 0 {
		if seconds > 300 {
			seconds = 300
		}
		return time.Duration(seconds) * time.Second
	}
	if when, err := http.ParseTime(value); err == nil {
		d := time.Until(when)
		if d > 5*time.Minute {
			return 5 * time.Minute
		}
		if d > 0 {
			return d
		}
	}
	return 0
}

func (c *client) heartbeat(ctx context.Context, id uint64) (bool, error) {
	var response struct {
		Cancel bool `json:"cancel"`
	}
	err := c.post(ctx, "/worker/heartbeat", map[string]uint64{"task_id": id}, &response)
	return response.Cancel, err
}
