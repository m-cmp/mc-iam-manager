package repository

import (
	"errors"
	"fmt"

	"github.com/m-cmp/mc-iam-manager/model"
	"gorm.io/gorm"
)

// CspSamlRolePairRepository Keycloak Role 쌍 상태 레포지토리
type CspSamlRolePairRepository struct {
	db *gorm.DB
}

// NewCspSamlRolePairRepository 새 CspSamlRolePairRepository 인스턴스 생성
func NewCspSamlRolePairRepository(db *gorm.DB) *CspSamlRolePairRepository {
	return &CspSamlRolePairRepository{db: db}
}

// Find 소유자·SAML 클라이언트·쌍이 같은 행. 없으면 nil
func (r *CspSamlRolePairRepository) Find(ownerType string, ownerID uint, samlClientID, pair string) (*model.CspSamlRolePair, error) {
	var row model.CspSamlRolePair
	err := r.db.Where("owner_type = ? AND owner_id = ? AND saml_client_id = ? AND pair = ?", ownerType, ownerID, samlClientID, pair).First(&row).Error
	if errors.Is(err, gorm.ErrRecordNotFound) {
		return nil, nil
	}
	if err != nil {
		return nil, fmt.Errorf("failed to get SAML role pair: %w", err)
	}
	return &row, nil
}

// ListByOwner 소유자의 모든 쌍
func (r *CspSamlRolePairRepository) ListByOwner(ownerType string, ownerID uint) ([]*model.CspSamlRolePair, error) {
	var rows []*model.CspSamlRolePair
	if err := r.db.Where("owner_type = ? AND owner_id = ?", ownerType, ownerID).Order("id").Find(&rows).Error; err != nil {
		return nil, fmt.Errorf("failed to list SAML role pairs: %w", err)
	}
	return rows, nil
}

// Save 쌍 상태를 저장한다 (ID 가 없으면 새로 만든다)
func (r *CspSamlRolePairRepository) Save(row *model.CspSamlRolePair) error {
	if err := r.db.Save(row).Error; err != nil {
		return fmt.Errorf("failed to save SAML role pair: %w", err)
	}
	return nil
}

// ListBySamlPair 같은 SAML 클라이언트의 같은 쌍을 쓰는 기록 (소유자와 관계없이)
func (r *CspSamlRolePairRepository) ListBySamlPair(samlClientID, pair string) ([]*model.CspSamlRolePair, error) {
	var rows []*model.CspSamlRolePair
	if err := r.db.Where("saml_client_id = ? AND pair = ?", samlClientID, pair).Order("id").Find(&rows).Error; err != nil {
		return nil, err
	}
	return rows, nil
}

// OwnerIDs 기록이 있는 소유자 ID
func (r *CspSamlRolePairRepository) OwnerIDs(ownerType string) ([]uint, error) {
	var ids []uint
	if err := r.db.Model(&model.CspSamlRolePair{}).Where("owner_type = ?", ownerType).Distinct().Order("owner_id").Pluck("owner_id", &ids).Error; err != nil {
		return nil, err
	}
	return ids, nil
}

// Delete 기록 삭제
func (r *CspSamlRolePairRepository) Delete(row *model.CspSamlRolePair) error {
	return r.db.Delete(&model.CspSamlRolePair{}, row.ID).Error
}
