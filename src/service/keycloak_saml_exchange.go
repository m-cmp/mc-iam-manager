package service

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"log"
	"net/http"
	"net/url"
	"strings"
	"sync"
	"time"

	"github.com/m-cmp/mc-iam-manager/config"
)

// 서비스 계정으로 SAML assertion 을 받는다 (IAM-TECH-058). 사용자 비밀번호를 쓰지 않는다.
//   client_credentials(refresh token 포함 → Keycloak 세션이 생긴다) → SAML 토큰 교환 → logout
// 관리용과 사용자용은 교환 클라이언트와 SAML 클라이언트가 모두 다르다.
// secret 은 Keycloak 관리 API 로 읽어 메모리에만 둔다. assertion 은 캐시하지 않는다.

const (
	// 교환 클라이언트. RoleSessionName 이 service-account-<ID> 이고 64자 이하여야 하므로 ID 는 48자 이하
	SamlExchangeClientManagement = "mciam-saml-mgmt"
	SamlExchangeClientIssue      = "mciam-saml-issue"

	// AWS 가 받는 SAMLAssertion 최대 길이 (base64)
	maxAwsSamlResponseLength = 100000

	kcLogoutTimeout = 5 * time.Second
)

// samlAssertionIssuer 교환 클라이언트로 SAMLResponse(base64)를 받는다 (테스트는 fake)
type samlAssertionIssuer interface {
	Issue(ctx context.Context, exchangeClientID, samlClientID string) (string, error)
}

type keycloakSamlIssuer struct {
	mu      sync.Mutex
	secrets map[string]string
}

var defaultSamlIssuer = &keycloakSamlIssuer{secrets: map[string]string{}}

func samlSecretKey(exchangeClientID string) string {
	return config.KC.Host + "|" + config.KC.Realm + "|" + exchangeClientID
}

// secretFor 캐시에 있으면 그것을, 없으면 관리 API 로 읽어 캐시에 둔다
func (i *keycloakSamlIssuer) secretFor(ctx context.Context, exchangeClientID string) (string, error) {
	key := samlSecretKey(exchangeClientID)
	i.mu.Lock()
	cached := i.secrets[key]
	i.mu.Unlock()
	if cached != "" {
		return cached, nil
	}
	admin, err := newKcAdmin(ctx)
	if err != nil {
		return "", err
	}
	client, err := admin.findClient(ctx, exchangeClientID)
	if err != nil {
		return "", err
	}
	if client == nil {
		return "", fmt.Errorf("Keycloak exchange client %s does not exist; run the Keycloak SAML setup first", exchangeClientID)
	}
	var cred struct {
		Value string `json:"value"`
	}
	if err := admin.do(ctx, "client secret lookup", http.MethodGet, "/clients/"+client.ID+"/client-secret", nil, &cred); err != nil {
		return "", err
	}
	if cred.Value == "" {
		return "", fmt.Errorf("Keycloak exchange client %s has no secret", exchangeClientID)
	}
	i.mu.Lock()
	i.secrets[key] = cred.Value
	i.mu.Unlock()
	return cred.Value, nil
}

// forget 실패한 secret 이 아직 캐시에 있을 때만 지운다 (다른 호출이 새로 읽은 값은 남긴다)
func (i *keycloakSamlIssuer) forget(exchangeClientID, used string) {
	key := samlSecretKey(exchangeClientID)
	i.mu.Lock()
	if i.secrets[key] == used {
		delete(i.secrets, key)
	}
	i.mu.Unlock()
}

// Issue 401 이면 secret 이 바뀐 것으로 보고 한 번만 다시 읽어 처음부터 시도한다
func (i *keycloakSamlIssuer) Issue(ctx context.Context, exchangeClientID, samlClientID string) (string, error) {
	if config.KC == nil || config.KC.Client == nil {
		return "", errors.New("keycloak configuration not initialized")
	}
	var lastErr error
	for attempt := 0; attempt < 2; attempt++ {
		secret, err := i.secretFor(ctx, exchangeClientID)
		if err != nil {
			return "", err
		}
		resp, err := exchangeSamlAssertion(ctx, exchangeClientID, secret, samlClientID)
		if err == nil {
			return resp, nil
		}
		lastErr = err
		if kcCallStatus(err) != http.StatusUnauthorized {
			return "", err
		}
		i.forget(exchangeClientID, secret)
	}
	return "", lastErr
}

// kcForm client 인증을 포함한 form 요청. 2xx 가 아니면 상태 코드만 담은 오류다
func kcForm(ctx context.Context, op, path, clientID, secret string, form url.Values, out interface{}) error {
	form.Set("client_id", clientID)
	form.Set("client_secret", secret)
	endpoint := config.KC.Host + "/realms/" + url.PathEscape(config.KC.Realm) + "/protocol/openid-connect/" + path
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, endpoint, strings.NewReader(form.Encode()))
	if err != nil {
		return &kcCallError{Op: op, Reason: "invalid request"}
	}
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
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

func exchangeSamlAssertion(ctx context.Context, exchangeClientID, secret, samlClientID string) (string, error) {
	var token struct {
		AccessToken  string `json:"access_token"`
		RefreshToken string `json:"refresh_token"`
	}
	if err := kcForm(ctx, "service account token request", "token", exchangeClientID, secret,
		url.Values{"grant_type": {"client_credentials"}}, &token); err != nil {
		return "", err
	}
	if token.RefreshToken != "" {
		// 교환이 실패해도 세션을 남기지 않는다. 요청이 취소됐어도 logout 은 보낸다
		defer func() {
			lctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), kcLogoutTimeout)
			defer cancel()
			if err := kcForm(lctx, "logout", "logout", exchangeClientID, secret, url.Values{"refresh_token": {token.RefreshToken}}, nil); err != nil {
				log.Printf("[WARN] SAML exchange client %s: %v; the Keycloak session remains until it expires", exchangeClientID, err)
			}
		}()
	}
	if token.AccessToken == "" || token.RefreshToken == "" {
		return "", fmt.Errorf("Keycloak exchange client %s did not return an access token and a refresh token; check client_credentials.use_refresh_token", exchangeClientID)
	}

	var exchanged struct {
		AccessToken string `json:"access_token"`
	}
	if err := kcForm(ctx, "SAML token exchange", "token", exchangeClientID, secret, url.Values{
		"grant_type":           {"urn:ietf:params:oauth:grant-type:token-exchange"},
		"subject_token":        {token.AccessToken},
		"subject_token_type":   {"urn:ietf:params:oauth:token-type:access_token"},
		"requested_token_type": {"urn:ietf:params:oauth:token-type:saml2"},
		"audience":             {samlClientID},
	}, &exchanged); err != nil {
		return "", err
	}
	xml, err := decodeBase64URLToString(exchanged.AccessToken)
	if err != nil || !strings.Contains(xml, "Assertion") {
		return "", &kcCallError{Op: "SAML token exchange", Reason: "invalid response"}
	}
	resp := base64.StdEncoding.EncodeToString([]byte(buildSAMLResponse(xml, extractRecipientFromAssertion(xml))))
	if len(resp) > maxAwsSamlResponseLength {
		return "", fmt.Errorf("the SAML response is %d characters, over the AWS limit of %d; reduce the role pairs of %s", len(resp), maxAwsSamlResponseLength, exchangeClientID)
	}
	return resp, nil
}
