package service

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"time"

	"github.com/m-cmp/mc-iam-manager/config"
)

// SAML 교환·설정용 Keycloak 호출 (IAM-TECH-058).
// 응답에 secret·토큰·assertion 이 있을 수 있으므로 오류에는 작업 이름과 상태 코드만 담고, 본문은 로그·오류에 넣지 않는다.
// 같은 이유로 gocloak 의 Client·CredentialRepresentation 을 쓰지 않는다(문자열로 출력하면 secret 이 나온다).

const (
	kcSamlHTTPTimeout      = 15 * time.Second
	kcSamlMaxResponseBytes = 4 << 20
)

// kcSamlHTTPClient 리다이렉트를 따라가지 않는다 (client secret 을 다른 주소로 보내지 않기 위해)
var kcSamlHTTPClient = &http.Client{
	Timeout:       kcSamlHTTPTimeout,
	CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse },
}

// kcCallError Keycloak 호출 실패. Status 0 은 응답을 받지 못했거나 응답 형식이 잘못된 경우
type kcCallError struct {
	Op     string
	Status int
	Reason string
}

func (e *kcCallError) Error() string {
	if e.Status != 0 {
		return fmt.Sprintf("Keycloak %s failed (HTTP %d)", e.Op, e.Status)
	}
	return fmt.Sprintf("Keycloak %s failed (%s)", e.Op, e.Reason)
}

func kcCallStatus(err error) int {
	var ce *kcCallError
	if errors.As(err, &ce) {
		return ce.Status
	}
	return 0
}

// kcSend 요청을 보내고 본문을 읽는다. 전송 오류의 원문(주소 포함)은 돌려주지 않는다
func kcSend(op string, req *http.Request) (int, []byte, error) {
	resp, err := kcSamlHTTPClient.Do(req)
	if err != nil {
		reason := "connection failed"
		if errors.Is(err, context.DeadlineExceeded) || errors.Is(err, context.Canceled) {
			reason = "timed out or canceled"
		}
		return 0, nil, &kcCallError{Op: op, Reason: reason}
	}
	defer resp.Body.Close()
	body, err := io.ReadAll(io.LimitReader(resp.Body, kcSamlMaxResponseBytes+1))
	if err != nil || len(body) > kcSamlMaxResponseBytes {
		return 0, nil, &kcCallError{Op: op, Reason: "invalid response"}
	}
	return resp.StatusCode, body, nil
}

// kcAdmin 관리자 토큰으로 설정된 realm 의 관리 API 를 부른다
type kcAdmin struct {
	base  string // {host}/admin/realms/{realm}
	token string
}

func newKcAdmin(ctx context.Context) (*kcAdmin, error) {
	if config.KC == nil || config.KC.Client == nil {
		return nil, errors.New("keycloak configuration not initialized")
	}
	token, err := config.KC.LoginAdmin(ctx)
	if err != nil || token == nil || token.AccessToken == "" {
		return nil, &kcCallError{Op: "admin login", Reason: "login failed"}
	}
	return &kcAdmin{base: config.KC.Host + "/admin/realms/" + url.PathEscape(config.KC.Realm), token: token.AccessToken}, nil
}

// do in 을 JSON 으로 보내고 2xx 응답을 out 에 담는다 (out 이 nil 이면 본문을 버린다)
func (a *kcAdmin) do(ctx context.Context, op, method, path string, in, out interface{}) error {
	var body io.Reader
	if in != nil {
		b, err := json.Marshal(in)
		if err != nil {
			return &kcCallError{Op: op, Reason: "invalid request"}
		}
		body = bytes.NewReader(b)
	}
	req, err := http.NewRequestWithContext(ctx, method, a.base+path, body)
	if err != nil {
		return &kcCallError{Op: op, Reason: "invalid request"}
	}
	req.Header.Set("Authorization", "Bearer "+a.token)
	req.Header.Set("Content-Type", "application/json")
	status, raw, err := kcSend(op, req)
	if err != nil {
		return err
	}
	if status < 200 || status > 299 {
		return &kcCallError{Op: op, Status: status}
	}
	if out != nil && json.Unmarshal(raw, out) != nil {
		return &kcCallError{Op: op, Reason: "invalid response"}
	}
	return nil
}

// kcClientRep 클라이언트 설정 중 비교에 쓰는 값. secret 은 읽지 않는다
type kcClientRep struct {
	ID                        string            `json:"id"`
	ClientID                  string            `json:"clientId"`
	Protocol                  string            `json:"protocol"`
	Enabled                   bool              `json:"enabled"`
	PublicClient              bool              `json:"publicClient"`
	ServiceAccountsEnabled    bool              `json:"serviceAccountsEnabled"`
	DirectAccessGrantsEnabled bool              `json:"directAccessGrantsEnabled"`
	StandardFlowEnabled       bool              `json:"standardFlowEnabled"`
	ImplicitFlowEnabled       bool              `json:"implicitFlowEnabled"`
	FullScopeAllowed          bool              `json:"fullScopeAllowed"`
	AdminURL                  string            `json:"adminUrl"`
	Attributes                map[string]string `json:"attributes"`
	DefaultClientScopes       []string          `json:"defaultClientScopes"`
	ProtocolMappers           []kcMapperRep     `json:"protocolMappers"`
}

type kcMapperRep struct {
	Name           string            `json:"name"`
	ProtocolMapper string            `json:"protocolMapper"`
	Config         map[string]string `json:"config"`
}

// findClient clientId 가 정확히 같은 클라이언트. 없으면 nil. 응답 형식이 잘못되면 "없음"이 아니라 오류다
func (a *kcAdmin) findClient(ctx context.Context, clientID string) (*kcClientRep, error) {
	const op = "client lookup"
	var list []*kcClientRep
	if err := a.do(ctx, op, http.MethodGet, "/clients?clientId="+url.QueryEscape(clientID), nil, &list); err != nil {
		return nil, err
	}
	if list == nil {
		return nil, &kcCallError{Op: op, Reason: "invalid response"}
	}
	var found *kcClientRep
	for _, c := range list {
		if c == nil || c.ClientID == "" || c.ID == "" {
			return nil, &kcCallError{Op: op, Reason: "invalid response"}
		}
		if found == nil && c.ClientID == clientID {
			found = c
		}
	}
	return found, nil
}
