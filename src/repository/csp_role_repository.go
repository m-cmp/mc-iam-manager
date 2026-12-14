package repository

import (
	"fmt"

	"github.com/m-cmp/mc-iam-manager/model"
	"gorm.io/gorm"
)

// CspRoleRepository CSP 역할 레포지토리
type CspRoleRepository struct {
	db *gorm.DB
}

// NewCspRoleRepository 새 CspRoleRepository 인스턴스 생성
func NewCspRoleRepository(db *gorm.DB) *CspRoleRepository {
	return &CspRoleRepository{
		db: db,
	}
}

// CreateCspRoleRecord DB에 CSP 역할 레코드를 생성합니다. (DB 전용)
func (r *CspRoleRepository) CreateCspRoleRecord(role *model.CspRole) error {
	if err := r.db.Create(role).Error; err != nil {
		return fmt.Errorf("failed to create CSP role in database: %v", err)
	}
	return nil
}

// UpdateCspRoleRecord DB의 CSP 역할 레코드를 업데이트합니다. (DB 전용)
func (r *CspRoleRepository) UpdateCspRoleRecord(role *model.CspRole) error {
	if err := r.db.Save(role).Error; err != nil {
		return fmt.Errorf("failed to update CSP role in database: %v", err)
	}
	return nil
}

// Delete AWS IAM Role을 삭제합니다.
// DeleteCspRoleRecord CspRole(mcmp_role_csp_roles) 레코드를 cascade 삭제한다.
// 이 레코드를 참조하는 RoleMasterCspRoleMapping은 호출 전에 별도로 정리되어야 한다
// (RoleRepository.DeleteRoleCspRoleMappingsByCspRoleID). 실제 클라우드 리소스 삭제는
// CspType별로 분기가 필요해 서비스 레이어(CspRoleService.DeleteCspRole)에서 처리한다.
func (r *CspRoleRepository) DeleteCspRoleRecord(id uint) error {
	return r.db.Transaction(func(tx *gorm.DB) error {
		if err := tx.Where("csp_role_id = ?", id).Delete(&model.CspRolePolicyMapping{}).Error; err != nil {
			return fmt.Errorf("CSP 역할 정책 매핑 삭제 실패: %w", err)
		}
		// CspRolePermission(mcmp_csp_role_permissions)은 main.go의 AutoMigrate 목록에
		// 포함된 적이 없어 어떤 환경에도 테이블이 존재하지 않는다.
		// 여기서 삭제를 시도하면 항상 500 에러가 난다 — IAM-BUG-021.
		if err := tx.Where("id = ?", id).Delete(&model.CspRole{}).Error; err != nil {
			return fmt.Errorf("CSP 역할 삭제 실패: %w", err)
		}
		return nil
	})
}

// GetRole 역할 정보 조회
// FindAllFromDB DB에 저장된 모든 CspRole 레코드를 조회합니다.
func (r *CspRoleRepository) FindAllFromDB() ([]*model.CspRole, error) {
	var roles []*model.CspRole
	if err := r.db.Order("id").Find(&roles).Error; err != nil {
		return nil, fmt.Errorf("failed to list CSP roles from DB: %w", err)
	}
	return roles, nil
}

func (r *CspRoleRepository) GetRoleByID(cspRoleId uint) (*model.CspRole, error) {
	var role model.CspRole
	if err := r.db.Where("id = ?", cspRoleId).First(&role).Error; err != nil {
		return nil, fmt.Errorf("failed to get role: %w", err)
	}
	return &role, nil
}

// GetRole 역할 정보 조회
func (r *CspRoleRepository) GetCspRoleByName(roleName string, cspType string) (*model.CspRole, error) {
	var role model.CspRole
	if err := r.db.Where("name = ? AND csp_type = ?", roleName, cspType).First(&role).Error; err != nil {
		if err == gorm.ErrRecordNotFound {
			return nil, nil // 역할이 존재하지 않음
		}
		return nil, fmt.Errorf("failed to get role: %w", err)
	}
	return &role, nil
}

// GetRole 역할 정보 조회. 같은이름의 역할에 cspType 이 다를 수 있음
func (r *CspRoleRepository) GetCspRolesByName(roleName string) ([]*model.CspRole, error) {
	var roles []*model.CspRole
	if err := r.db.Where("name = ?", roleName).Find(&roles).Error; err != nil {
		return nil, err
	}
	return roles, nil
}

// ExistCspRoleByName 이름으로 CSP 역할 존재 여부 확인 (CspRole 테이블에서)
func (r *CspRoleRepository) ExistCspRoleByName(roleName string) (bool, error) {
	var count int64
	if err := r.db.Model(&model.CspRole{}).Where("name = ?", roleName).Count(&count).Error; err != nil {
		return false, fmt.Errorf("failed to check CSP role existence: %w", err)
	}
	return count > 0, nil
}

func (r *CspRoleRepository) ExistCspRoleByNameAndType(roleName string, cspType string) (bool, error) {
	var count int64
	if err := r.db.Model(&model.CspRole{}).Where("name = ? AND csp_type = ?", roleName, cspType).Count(&count).Error; err != nil {
		return false, fmt.Errorf("failed to check CSP role existence: %w", err)
	}
	return count > 0, nil
}

// ExistsCspRoleByID ID로 CSP 역할 존재 여부 확인
func (r *CspRoleRepository) ExistsCspRoleByID(id uint) (bool, error) {
	var count int64
	if err := r.db.Model(&model.CspRole{}).Where("id = ?", id).Count(&count).Error; err != nil {
		return false, err
	}
	return count > 0, nil
}

// GetByCspAccountID CspAccountID로 CspRole 목록 조회 (CspIdpConfig Preload)
func (r *CspRoleRepository) GetByCspAccountID(accountID uint) ([]*model.CspRole, error) {
	var roles []*model.CspRole
	if err := r.db.Preload("CspIdpConfig").Where("csp_account_id = ?", accountID).Find(&roles).Error; err != nil {
		return nil, fmt.Errorf("failed to get CSP roles by account ID: %w", err)
	}
	return roles, nil
}

// FindForAccountReadiness 계정 readiness 판정 대상 CspRole 조회 (CspIdpConfig Preload).
// 같은 CSP 타입이면서 csp_account_id 가 이 계정이거나 미기록(NULL)인 역할을 반환한다.
// 다른 계정에 명시적으로 연결된 역할은 제외한다.
func (r *CspRoleRepository) FindForAccountReadiness(cspType string, accountID uint) ([]*model.CspRole, error) {
	var roles []*model.CspRole
	if err := r.db.Preload("CspIdpConfig").
		Where("csp_type = ? AND (csp_account_id = ? OR csp_account_id IS NULL)", cspType, accountID).
		Order("id").
		Find(&roles).Error; err != nil {
		return nil, fmt.Errorf("failed to get CSP roles for account readiness: %w", err)
	}
	return roles, nil
}
