package logx

import (
	"bytes"
	"encoding/json"
	"io"
	"net/http"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	serverchansdk "github.com/easychen/serverchan-sdk-golang"
	"github.com/sirupsen/logrus"
	"github.com/stretchr/testify/require"
)

type roundTripFunc func(*http.Request) (*http.Response, error)

func (f roundTripFunc) RoundTrip(req *http.Request) (*http.Response, error) {
	return f(req)
}

type capturedRequest struct {
	Method      string
	URL         string
	ContentType string
	Body        map[string]any
}

type syncBuffer struct {
	mu  sync.Mutex
	buf bytes.Buffer
}

func (b *syncBuffer) Write(p []byte) (int, error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.buf.Write(p)
}

func (b *syncBuffer) String() string {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.buf.String()
}

func mockDefaultTransport(t *testing.T, fn roundTripFunc) {
	t.Helper()
	orig := http.DefaultTransport
	http.DefaultTransport = fn
	t.Cleanup(func() {
		http.DefaultTransport = orig
	})
}

func TestAlertHookLevels(t *testing.T) {
	hook := &AlertHook{SendKey: "scx-12345-AbCdEfGhIjKlMnOpQrStUvWx"}
	require.Equal(t, []logrus.Level{
		logrus.ErrorLevel,
		logrus.FatalLevel,
		logrus.PanicLevel,
	}, hook.Levels())
}

func TestServerChanResolveURL(t *testing.T) {
	validCases := []struct {
		name        string
		sendKey     string
		expectedURL string
	}{
		{
			name:        "ServerChan Max preserves case",
			sendKey:     "scx-12345-AbCdEfGhIjKlMnOpQrStUvWx",
			expectedURL: "https://12345.max.ft07.com/scx-12345-AbCdEfGhIjKlMnOpQrStUvWx.send",
		},
		{
			name:        "ServerChan 3 (sctp)",
			sendKey:     "sctp12345tAbCdEf",
			expectedURL: "https://12345.push.ft07.com/send/sctp12345tAbCdEf.send",
		},
		{
			name:        "ServerChan Turbo (SCT)",
			sendKey:     "SCT12345TAbCdEf",
			expectedURL: "https://sctapi.ftqq.com/SCT12345TAbCdEf.send",
		},
	}

	for _, tc := range validCases {
		t.Run(tc.name, func(t *testing.T) {
			gotURL, err := serverchansdk.ResolveURL(tc.sendKey)
			require.NoError(t, err)
			require.Equal(t, tc.expectedURL, gotURL)
		})
	}

	invalidKeys := []string{
		"scx-0-abc",
		"scx-abc-def",
		"scx-1-",
		"scx-1",
	}

	for _, invalidKey := range invalidKeys {
		t.Run("invalid_"+invalidKey, func(t *testing.T) {
			gotURL, err := serverchansdk.ResolveURL(invalidKey)
			require.Error(t, err)
			require.Empty(t, gotURL)
			require.NotContains(t, err.Error(), invalidKey)
		})
	}
}

func TestAlertHookFireRoutingAndPayload(t *testing.T) {
	cases := []struct {
		name        string
		sendKey     string
		expectedURL string
	}{
		{
			name:        "ServerChan Max preserves case",
			sendKey:     "scx-12345-AbCdEfGhIjKlMnOpQrStUvWx",
			expectedURL: "https://12345.max.ft07.com/scx-12345-AbCdEfGhIjKlMnOpQrStUvWx.send",
		},
		{
			name:        "ServerChan 3 (sctp)",
			sendKey:     "sctp12345tAbCdEf",
			expectedURL: "https://12345.push.ft07.com/send/sctp12345tAbCdEf.send",
		},
		{
			name:        "ServerChan Turbo (SCT)",
			sendKey:     "SCT12345TAbCdEf",
			expectedURL: "https://sctapi.ftqq.com/SCT12345TAbCdEf.send",
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			capturedCh := make(chan capturedRequest, 1)
			mockDefaultTransport(t, func(req *http.Request) (*http.Response, error) {
				rawBody, err := io.ReadAll(req.Body)
				if err != nil {
					return nil, err
				}
				var payload map[string]any
				if err := json.Unmarshal(rawBody, &payload); err != nil {
					return nil, err
				}
				capturedCh <- capturedRequest{
					Method:      req.Method,
					URL:         req.URL.String(),
					ContentType: req.Header.Get("Content-Type"),
					Body:        payload,
				}
				return &http.Response{
					StatusCode: http.StatusOK,
					Header:     http.Header{"Content-Type": []string{"application/json"}},
					Body:       io.NopCloser(strings.NewReader(`{"code":0,"message":"success"}`)),
				}, nil
			})

			origOut := logrus.StandardLogger().Out
			origLevel := logrus.GetLevel()
			var logBuf syncBuffer
			logrus.SetOutput(&logBuf)
			logrus.SetLevel(logrus.InfoLevel)
			t.Cleanup(func() {
				logrus.SetOutput(origOut)
				logrus.SetLevel(origLevel)
			})

			hook := &AlertHook{SendKey: tc.sendKey}
			err := hook.Fire(&logrus.Entry{
				Level:   logrus.ErrorLevel,
				Message: "database connection lost",
			})
			require.NoError(t, err)

			select {
			case got := <-capturedCh:
				require.Equal(t, http.MethodPost, got.Method)
				require.Equal(t, tc.expectedURL, got.URL)
				require.Equal(t, "application/json;charset=utf-8", got.ContentType)
				require.Equal(t, "ACMBot", got.Body["title"])
				require.Equal(t, "database connection lost", got.Body["desp"])
				require.Equal(t, "服务器报警|ACMBot", got.Body["tags"])
			case <-time.After(2 * time.Second):
				t.Fatalf("timed out waiting for serverchan HTTP request; logs=%q", logBuf.String())
			}

			// Wait for the alert goroutine to finish logging before cleanup restores logrus output.
			require.Eventually(t, func() bool {
				return strings.Contains(logBuf.String(), ">>> [ALERT] 发送提示: database connection lost")
			}, 2*time.Second, 10*time.Millisecond)
			require.NotContains(t, logBuf.String(), "failed to send alert to serverchan")
		})
	}
}

func TestAlertHookInvalidScxSendKeysRejectedWithoutFallbackOrLeak(t *testing.T) {
	invalidKeys := []string{
		"scx-0-abc",
		"scx-abc-def",
		"scx-1-",
		"scx-1",
	}

	for _, invalidKey := range invalidKeys {
		t.Run(invalidKey, func(t *testing.T) {
			var called atomic.Bool
			mockDefaultTransport(t, func(req *http.Request) (*http.Response, error) {
				called.Store(true)
				return &http.Response{
					StatusCode: http.StatusOK,
					Header:     http.Header{"Content-Type": []string{"application/json"}},
					Body:       io.NopCloser(strings.NewReader(`{"code":0,"message":"unexpected"}`)),
				}, nil
			})

			// Direct SDK check: explicit error, no HTTP request, no key leak.
			resp, err := serverchansdk.ScSend(invalidKey, "ACMBot", "alert body", &serverchansdk.ScSendOptions{
				Tags: "服务器报警|ACMBot",
			})
			require.Error(t, err)
			require.Nil(t, resp)
			require.False(t, called.Load(), "invalid scx- key must not trigger HTTP request or fall back to sctapi.ftqq.com")
			require.NotContains(t, err.Error(), invalidKey, "error message must not leak sendkey")

			// Hook integration check: logs warning error without making any HTTP request or leaking key.
			origOut := logrus.StandardLogger().Out
			origLevel := logrus.GetLevel()
			var logBuf syncBuffer
			logrus.SetOutput(&logBuf)
			logrus.SetLevel(logrus.InfoLevel)
			t.Cleanup(func() {
				logrus.SetOutput(origOut)
				logrus.SetLevel(origLevel)
			})

			hook := &AlertHook{SendKey: invalidKey}
			require.NoError(t, hook.Fire(&logrus.Entry{
				Level:   logrus.ErrorLevel,
				Message: "unexpected panic",
			}))

			require.Eventually(t, func() bool {
				return strings.Contains(logBuf.String(), ">>> [ALERT] 发送提示: unexpected panic")
			}, 2*time.Second, 10*time.Millisecond)

			logs := logBuf.String()
			require.False(t, called.Load(), "hook must not send HTTP request for invalid scx- key")
			require.Contains(t, logs, "failed to send alert to serverchan:")
			require.NotContains(t, logs, invalidKey, "warning log must not leak sendkey")
		})
	}
}
