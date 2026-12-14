package service

import (
	"errors"
	"fmt"
	"regexp"
	"strings"

	"github.com/m-cmp/mc-iam-manager/model"
)

// 임시자격증명 region 결정 (IAM-BUG-065, 2026-11-27 결정)
//
//   1. 요청 region 이 있으면 그 값 (source=request)
//   2. 없으면 대상 CspRole 이 속한 CSP 계정의 account_info.region (source=account)
//   3. 둘 다 없으면 CSP 별 기본 리전(서울, 서울이 없으면 가장 가까운 리전) (source=default) + 경고
//      - aws: ap-northeast-2, tencent: ap-seoul, alibaba: ap-northeast-2
//      - 표에 없는 CSP(gcp·azure 등): region 없이 진행 (source=none). gcp STS 는 region 을 쓰지 않는다
//
// 실행 중에는 env AWS_REGION 을 쓰지 않는다 (env 는 최초 설정에만). 기본 리전은 아래 표 하나뿐이다.
// 발급·진단·readiness·연결 테스트가 이 함수 하나를 쓴다.

// CSP region 출처
const (
	RegionSourceRequest = "request"
	RegionSourceAccount = "account"
	RegionSourceDefault = "default"
	RegionSourceNone    = "none"
)

// awsDefaultRegion region 이 정해지지 않은 aws 호출의 기본 리전 (서울)
const awsDefaultRegion = "ap-northeast-2"

// cspDefaultRegions 요청·계정 모두 region 이 없을 때 쓰는 CSP 별 기본 리전 (서울)
var cspDefaultRegions = map[string]string{
	"aws":     awsDefaultRegion,
	"tencent": "ap-seoul",
	"alibaba": "ap-northeast-2",
}

// ErrInvalidRegion region 형식 오류 (400 invalid_region)
var ErrInvalidRegion = errors.New("invalid region format")

// regionPattern CSP 리전 코드 형식만 본다 (예: ap-northeast-2, us-gov-west-1, cn-hangzhou, ap-seoul, asia-northeast3)
var regionPattern = regexp.MustCompile(`^[a-z]{2,}(-[a-z0-9]+){1,3}$`)

// DefaultCspRegion CSP 별 기본 리전 (없으면 빈 값)
func DefaultCspRegion(cspType string) string {
	return cspDefaultRegions[strings.ToLower(cspType)]
}

// ValidateRegionFormat 리전 코드 형식 검증 (빈 값은 호출하는 쪽이 판단)
func ValidateRegionFormat(region string) error {
	if !regionPattern.MatchString(region) {
		return fmt.Errorf("%w: %q", ErrInvalidRegion, region)
	}
	return nil
}

// CspRegion region 결정 결과
type CspRegion struct {
	// Region 응답에 싣는 region (source=none 이면 빈 값)
	Region string
	// Source request|account|default|none
	Source string
	// CallRegion CSP 호출(SDK·헤더)에 쓰는 region
	CallRegion string
	// Warning 사용자에게 알릴 내용 (계정 region 미설정으로 기본 리전 사용)
	Warning string
}

// ResolveCspRegion 요청 region → 계정 region → CSP 기본 리전 순으로 정한다. account 는 nil 일 수 있다.
func ResolveCspRegion(cspType, requested string, account *model.CspAccount) (CspRegion, error) {
	requested = strings.TrimSpace(requested)
	if requested != "" {
		if err := ValidateRegionFormat(requested); err != nil {
			return CspRegion{}, err
		}
		return CspRegion{Region: requested, Source: RegionSourceRequest, CallRegion: requested}, nil
	}
	if account != nil {
		if r := strings.TrimSpace(account.GetRegion()); r != "" {
			return CspRegion{Region: r, Source: RegionSourceAccount, CallRegion: r}, nil
		}
	}
	if d := DefaultCspRegion(cspType); d != "" {
		return CspRegion{
			Region:     d,
			Source:     RegionSourceDefault,
			CallRegion: d,
			Warning:    fmt.Sprintf("CSP 계정 region 미설정 — 기본 리전 %s 을 썼습니다. 요청 region 또는 CSP 계정 account_info.region 을 설정하세요", d),
		}, nil
	}
	return CspRegion{Source: RegionSourceNone}, nil
}

// cspRoleAccount CspRole 이 속한 CSP 계정 (CspRole.CspAccount, 없으면 소속 IdP Config 의 계정)
func cspRoleAccount(role *model.CspRole) *model.CspAccount {
	if role == nil {
		return nil
	}
	if role.CspAccount != nil {
		return role.CspAccount
	}
	if role.CspIdpConfig != nil && role.CspIdpConfig.CspAccount != nil {
		return role.CspIdpConfig.CspAccount
	}
	return nil
}
