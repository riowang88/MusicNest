package db

import (
	"context"
	"errors"
	"time"

	"gorm.io/gorm"
)

// WebSessionModel is a Web UI login session. ID is the SHA-256 (hex) of the
// session token: the token itself only ever lives in the client's cookie, so a
// leaked database does not hand out live sessions.
type WebSessionModel struct {
	ID         string    `gorm:"primaryKey;size:64"`
	Role       string    `gorm:"not null;size:16"`
	CSRFToken  string    `gorm:"not null;size:64"`
	CreatedAt  time.Time `gorm:"not null"`
	ExpiresAt  time.Time `gorm:"not null;index"`
	LastSeenAt time.Time
	IP         string `gorm:"size:64"`
	UserAgent  string `gorm:"size:256"`
}

func (WebSessionModel) TableName() string { return "web_sessions" }

// WebAuditLogModel records an admin action taken through the Web API. Detail
// must never contain secrets (cookies, passwords, API keys).
type WebAuditLogModel struct {
	ID        uint      `gorm:"primaryKey"`
	CreatedAt time.Time `gorm:"not null;index"`
	Actor     string    `gorm:"not null;size:16"`
	Action    string    `gorm:"not null;size:64;index"`
	Target    string    `gorm:"size:128"`
	Detail    string
	IP        string `gorm:"size:64"`
	Success   bool   `gorm:"not null;default:true"`
}

func (WebAuditLogModel) TableName() string { return "web_audit_logs" }

// migrateWebModels creates the Web/API tables in the data database.
func migrateWebModels(db *gorm.DB) error {
	return db.AutoMigrate(&WebSessionModel{}, &WebAuditLogModel{})
}

// ErrWebSessionNotFound is returned when a session id is unknown or expired.
var ErrWebSessionNotFound = errors.New("web session not found")

// CreateWebSession stores a new session.
func (r *Repository) CreateWebSession(ctx context.Context, s *WebSessionModel) error {
	return r.dataDB.WithContext(ctx).Create(s).Error
}

// FindWebSession returns the unexpired session with the given id.
func (r *Repository) FindWebSession(ctx context.Context, id string, now time.Time) (*WebSessionModel, error) {
	var s WebSessionModel
	err := r.dataDB.WithContext(ctx).Where("id = ? AND expires_at > ?", id, now).First(&s).Error
	if errors.Is(err, gorm.ErrRecordNotFound) {
		return nil, ErrWebSessionNotFound
	}
	if err != nil {
		return nil, err
	}
	return &s, nil
}

// TouchWebSession updates the last-seen timestamp.
func (r *Repository) TouchWebSession(ctx context.Context, id string, now time.Time) error {
	return r.dataDB.WithContext(ctx).Model(&WebSessionModel{}).Where("id = ?", id).Update("last_seen_at", now).Error
}

// DeleteWebSession removes one session (logout).
func (r *Repository) DeleteWebSession(ctx context.Context, id string) error {
	return r.dataDB.WithContext(ctx).Where("id = ?", id).Delete(&WebSessionModel{}).Error
}

// DeleteWebSessionsByRole removes every session of role except keepID
// (used after an admin password change to sign out other devices).
func (r *Repository) DeleteWebSessionsByRole(ctx context.Context, role, keepID string) (int64, error) {
	res := r.dataDB.WithContext(ctx).Where("role = ? AND id <> ?", role, keepID).Delete(&WebSessionModel{})
	return res.RowsAffected, res.Error
}

// DeleteExpiredWebSessions removes sessions that expired before now.
func (r *Repository) DeleteExpiredWebSessions(ctx context.Context, now time.Time) (int64, error) {
	res := r.dataDB.WithContext(ctx).Where("expires_at <= ?", now).Delete(&WebSessionModel{})
	return res.RowsAffected, res.Error
}

// AppendWebAudit records one audit entry.
func (r *Repository) AppendWebAudit(ctx context.Context, entry *WebAuditLogModel) error {
	success := entry.Success
	if err := r.dataDB.WithContext(ctx).Create(entry).Error; err != nil {
		return err
	}
	// The column has default:true and GORM skips a false zero value on insert
	// (even with Select), so failures were stored as successes. Write it
	// explicitly.
	if !success {
		entry.Success = false
		return r.dataDB.WithContext(ctx).Model(&WebAuditLogModel{}).Where("id = ?", entry.ID).Update("success", false).Error
	}
	return nil
}

// ListWebAudit returns up to limit entries with id < beforeID (0 = newest),
// newest first.
func (r *Repository) ListWebAudit(ctx context.Context, limit int, beforeID uint) ([]WebAuditLogModel, error) {
	q := r.dataDB.WithContext(ctx).Order("id DESC").Limit(limit)
	if beforeID > 0 {
		q = q.Where("id < ?", beforeID)
	}
	var out []WebAuditLogModel
	if err := q.Find(&out).Error; err != nil {
		return nil, err
	}
	return out, nil
}
