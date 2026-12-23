// Package model maps the tables for GORM. The schema itself comes only from
// migrations/, AutoMigrate is never used. These structs are not API answers:
// every package defines its own DTOs.
package model

import (
	"encoding/json"
	"time"
)

type User struct {
	ID           int64
	Username     string
	Email        string // lowercase
	PasswordHash string
	DisplayName  string
	Bio          string
	AvatarURL    *string
	Role         string `gorm:"default:member"`
	Visibility   string `gorm:"default:public"`
	BannedAt     *time.Time
	CreatedAt    time.Time
	UpdatedAt    time.Time
}

type RefreshToken struct {
	ID        int64
	UserID    int64
	TokenHash string
	ExpiresAt time.Time
	RevokedAt *time.Time
	CreatedAt time.Time
	UpdatedAt time.Time
}

type Image struct {
	ID          int64
	Slug        string
	Version     string
	Description string
	BaseImageID *int64
	RuntimeRef  string // the name shellcampd knows
	Digest      *string
	SizeBytes   *int64
	Status      string `gorm:"default:building"`
	Profile     string `gorm:"default:default"`
	MemoryMB    int32  `gorm:"column:memory_mb;default:256"`
	CPUMillis   int32  `gorm:"column:cpu_millis;default:1000"`
	Pids        int32  `gorm:"default:256"`
	CreatedAt   time.Time
	UpdatedAt   time.Time
}

type Category struct {
	ID        int64
	Slug      string
	Name      string
	SortOrder int
	CreatedAt time.Time
}

type Lab struct {
	ID               int64
	Slug             string
	Title            string
	Summary          string
	Description      string // markdown
	CategoryID       int64
	ImageID          int64
	AuthorID         *int64 // nil once the author is deleted
	Difficulty       string `gorm:"default:beginner"`
	EstimatedMinutes int    `gorm:"default:15"`
	Status           string `gorm:"default:draft"`
	Visibility       string `gorm:"default:public"`
	StartsCount      int64
	CompletionsCount int64
	PublishedAt      *time.Time
	CreatedAt        time.Time
	UpdatedAt        time.Time
}

type LabStep struct {
	ID           int64
	LabID        int64
	StepNumber   int
	Title        string
	Instructions string // markdown
	Hint         string
	CheckSpec    json.RawMessage `gorm:"type:jsonb"` // {"checks": [...]}, see checks.ParseSpec
	CreatedAt    time.Time
	UpdatedAt    time.Time
}

// Session states. Live ones are starting and running, at most one per user.
const (
	SessionStarting = "starting"
	SessionRunning  = "running"
	SessionStopping = "stopping"
	SessionStopped  = "stopped"
	SessionExpired  = "expired"
	SessionFailed   = "failed"
)

type Session struct {
	ID             string `gorm:"type:uuid;default:gen_random_uuid()"`
	UserID         int64
	LabID          int64
	ImageID        int64
	State          string `gorm:"default:starting"`
	SandboxID      *string
	EndReason      string
	Extensions     int
	StartedAt      *time.Time
	LastActivityAt time.Time `gorm:"default:now()"`
	ExpiresAt      time.Time
	EndedAt        *time.Time
	CreatedAt      time.Time
	UpdatedAt      time.Time
}

type StepCompletion struct {
	ID          int64
	UserID      int64
	StepID      int64
	SessionID   *string
	Untrusted   bool      // verified from inside the sandbox
	CompletedAt time.Time `gorm:"default:now()"`
}

type Classroom struct {
	ID          int64
	OwnerID     int64
	Name        string
	Description string
	JoinCode    string
	JoinMode    string `gorm:"default:request"`
	CreatedAt   time.Time
	UpdatedAt   time.Time
}

type ClassroomMember struct {
	ClassroomID int64     `gorm:"primaryKey;autoIncrement:false"`
	UserID      int64     `gorm:"primaryKey;autoIncrement:false"`
	Role        string    `gorm:"default:student"`
	Status      string    `gorm:"default:accepted"`
	JoinedAt    time.Time `gorm:"default:now()"`
}

type ClassroomLab struct {
	ClassroomID int64 `gorm:"primaryKey;autoIncrement:false"`
	LabID       int64 `gorm:"primaryKey;autoIncrement:false"`
	Position    int
	AssignedAt  time.Time `gorm:"default:now()"`
	DueAt       *time.Time
}

type AuditEntry struct {
	ID         int64
	ActorID    *int64
	Action     string
	TargetType string
	TargetID   string
	Metadata   json.RawMessage `gorm:"type:jsonb;default:'{}'"`
	CreatedAt  time.Time
}

func (AuditEntry) TableName() string { return "audit_log" }
