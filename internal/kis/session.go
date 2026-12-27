package kis

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"strings"
	"time"

	"github.com/kadragon/portfolio-manager/internal/models"
)

// rateLimitMaxRetries bounds how many times a GET rejected with EGW00201 is
// re-sent. rateLimitBackoff is the base wait, scaled linearly per attempt so
// the retries land in later per-second windows. Var so tests can shorten it.
const rateLimitMaxRetries = 3

var rateLimitBackoff = 500 * time.Millisecond

// Session issues authenticated KIS requests for one API key set. It owns token
// lookup, request headers, the EGW00123 token refresh, the EGW00201 backoff and
// the rt_cd check on GETs, so endpoint clients hold only their path, TR-ID,
// parameters and response parsing. Clients of the same key set share one Session.
type Session struct {
	HTTP      *http.Client
	BaseURL   string
	AppKey    string
	AppSecret string
	CustType  string
	Env       string
	Manager   *TokenManager
}

// response is one KIS reply. data is set only on replies returned by get.
type response struct {
	status int
	header http.Header
	body   []byte
	data   map[string]any
}

// TrIDForEnv selects the real or demo TR-ID based on KIS_ENV value.
func TrIDForEnv(env, realID, demoID string) (string, error) {
	env = strings.ToLower(strings.TrimSpace(env))
	if i := strings.IndexByte(env, '/'); i >= 0 {
		env = env[:i]
	}
	switch env {
	case "real", "prod":
		return realID, nil
	case "demo", "vps", "paper":
		return demoID, nil
	}
	return "", fmt.Errorf("kis: env must be real/prod or demo/vps/paper, got %q", env)
}

// get issues a GET and returns the decoded reply. It fails on HTTP >= 400, on a
// body that is not a JSON object, and on a non-zero rt_cd; an absent or empty
// rt_cd is accepted. headers adds to the standard request headers (e.g. tr_cont
// for balance pagination) and may be nil.
func (s *Session) get(path, trID string, params, headers map[string]string) (*response, error) {
	resp, err := s.withTokenRefresh(func(token string) (*response, error) {
		return s.getRateLimited(path, trID, token, params, headers)
	})
	if err != nil {
		return nil, err
	}
	if resp.status >= 400 {
		return nil, fmt.Errorf("KIS HTTP %d: %s", resp.status, resp.body)
	}
	if err := json.Unmarshal(resp.body, &resp.data); err != nil {
		return nil, fmt.Errorf("KIS response: json unmarshal: %w", err)
	}
	if err := raiseBizError(resp.data); err != nil {
		return nil, err
	}
	return resp, nil
}

// post submits an order and returns the raw KIS reply, including a non-zero
// rt_cd, which the order service interprets. The order is re-sent at most once,
// and only when KIS rejected it for an expired token (EGW00123). A failure after
// possible transmission is reported as models.ErrOrderOutcomeUnknown.
func (s *Session) post(ctx context.Context, path, trID string, payload map[string]string) (map[string]any, error) {
	data, err := json.Marshal(payload)
	if err != nil {
		return nil, err
	}
	resp, err := s.withTokenRefresh(func(token string) (*response, error) {
		req, err := http.NewRequestWithContext(ctx, http.MethodPost, s.BaseURL+path, bytes.NewReader(data))
		if err != nil {
			return nil, err
		}
		s.setHeaders(req, token, trID)
		req.Header.Set("content-type", "application/json; charset=utf-8")
		if err := ctx.Err(); err != nil {
			return nil, err
		}
		resp, err := s.send(req)
		if err != nil {
			var opErr *net.OpError
			if errors.As(err, &opErr) && opErr.Op == "dial" {
				return nil, err
			}
			return nil, fmt.Errorf("%w: %w", models.ErrOrderOutcomeUnknown, err)
		}
		return resp, nil
	})
	if err != nil {
		return nil, err
	}
	if (resp.status >= 300 && resp.status < 400) || resp.status == http.StatusBadGateway || resp.status == http.StatusGatewayTimeout {
		return nil, fmt.Errorf("%w: KIS HTTP %d: %s", models.ErrOrderOutcomeUnknown, resp.status, resp.body)
	}
	if resp.status >= 400 {
		return nil, fmt.Errorf("KIS HTTP %d: %s", resp.status, resp.body)
	}
	var result map[string]any
	if err := json.Unmarshal(resp.body, &result); err != nil {
		return nil, fmt.Errorf("%w: %w", models.ErrOrderOutcomeUnknown, err)
	}
	return result, nil
}

// withTokenRefresh calls send with the cached token and, when KIS answers that
// the token expired (EGW00123), once more with a refreshed one.
func (s *Session) withTokenRefresh(send func(token string) (*response, error)) (*response, error) {
	token, err := s.Manager.GetToken()
	if err != nil {
		return nil, err
	}
	resp, err := send(token)
	if err != nil || !IsTokenExpiredError(resp.status, resp.body) {
		return resp, err
	}
	token, err = s.Manager.RefreshToken()
	if err != nil {
		return nil, fmt.Errorf("KIS token refresh: %w", err)
	}
	return send(token)
}

// getRateLimited issues a GET, re-sending it with linear backoff while KIS
// rejects it with EGW00201. Only GETs retry: they are read-only, whereas order
// POSTs stay single-shot so a placement is never silently repeated.
func (s *Session) getRateLimited(path, trID, token string, params, headers map[string]string) (*response, error) {
	for attempt := 1; ; attempt++ {
		req, err := http.NewRequest(http.MethodGet, s.BaseURL+path, nil)
		if err != nil {
			return nil, err
		}
		q := req.URL.Query()
		for k, v := range params {
			q.Set(k, v)
		}
		req.URL.RawQuery = q.Encode()
		s.setHeaders(req, token, trID)
		for k, v := range headers {
			req.Header.Set(k, v)
		}
		resp, err := s.send(req)
		if err != nil || attempt > rateLimitMaxRetries || !IsRateLimitError(resp.status, resp.body) {
			return resp, err
		}
		time.Sleep(time.Duration(attempt) * rateLimitBackoff)
	}
}

func (s *Session) setHeaders(req *http.Request, token, trID string) {
	req.Header.Set("content-type", "application/json")
	req.Header.Set("authorization", "Bearer "+token)
	req.Header.Set("appkey", s.AppKey)
	req.Header.Set("appsecret", s.AppSecret)
	req.Header.Set("tr_id", trID)
	req.Header.Set("custtype", s.CustType)
}

func (s *Session) send(req *http.Request) (*response, error) {
	client := s.HTTP
	if req.Method == http.MethodPost {
		// Go follows 307/308 by replaying the mutation. Keep reads and the shared client unchanged.
		oneShot := *client
		oneShot.CheckRedirect = func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }
		client = &oneShot
	}
	resp, err := client.Do(req)
	if err != nil {
		return nil, err
	}
	defer func() { _ = resp.Body.Close() }()
	body, err := io.ReadAll(resp.Body)
	if err != nil {
		return nil, err
	}
	return &response{status: resp.StatusCode, header: resp.Header, body: body}, nil
}

func raiseBizError(data map[string]any) error {
	rtCd := strings.TrimSpace(strVal(data, "rt_cd"))
	if rtCd == "" || rtCd == "0" {
		return nil
	}
	return fmt.Errorf("KIS API error %w", &KisAPIBusinessError{
		Code:    strings.TrimSpace(strVal(data, "msg_cd")),
		Message: strings.TrimSpace(strVal(data, "msg1")),
	})
}
