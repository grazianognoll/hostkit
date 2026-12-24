package repository

import "time"

type Role string

const (
	RoleAdmin    Role = "admin"
	RoleClient   Role = "client"
	RoleReseller Role = "reseller"
)

type User struct {
	ID           int64
	TenantID     *int64
	Role         Role
	Username     string
	PasswordHash string
	Status       string
	CreatedAt    time.Time
	UpdatedAt    time.Time
}

type Tenant struct {
	ID                 int64
	ClientName         string
	LinuxUser          string
	SystemID           string
	UnixUID            int64
	ServiceStatusJobID int64 `json:"-"`
	BasePath           string
	Status             string
	AgentID            *int64
	ResellerID         string
	CreatedAt          time.Time
	UpdatedAt          time.Time
}

type Agent struct {
	ID                    int64
	Name                  string
	URL                   string
	Token                 string `json:"-"`
	Status                string
	State                 string
	Region                string
	Arch                  string
	HostMode              string
	PublicIPv4            string
	PublicIPv6            string
	IngressEndpoint       string
	BackupTargetJSON      string `json:"-"`
	CapabilitiesJSON      string
	CapacityCPUMillicores int64
	CapacityRAMMB         int64
	CapacityDiskMB        int64
	CapacityMaxTenants    int64
	ReservedCPUMillicores int64
	ReservedRAMMB         int64
	ReservedDiskMB        int64
	ReservedTenants       int64
	AgentBuild            string
	ProtocolVersion       string
	TLSSAN                string
	SPKIPinsJSON          string
	SigningKeyID          string
	SecondarySigningKeyID string
	SecondaryTokenEnc     string `json:"-"`
	LastSeenAt            *time.Time
	CreatedAt             time.Time
	UpdatedAt             time.Time
}

type TenantPlacement struct {
	TenantID   int64
	WebNodeID  *int64
	DBNodeID   *int64
	MailNodeID *int64
	Generation int64
	Pinned     bool
	State      string
	CreatedAt  time.Time
	UpdatedAt  time.Time
}

type TenantMigration struct {
	ID                    int64
	TenantID              int64
	SourceNodeID          *int64
	TargetNodeID          int64
	Status                string
	PlacementGeneration   int64
	ReservedCPUMillicores int64
	ReservedRAMMB         int64
	ReservedDiskMB        int64
	ReservedTenants       int64
	CurrentJobID          *int64
	BundleSHA256          string
	BundleBytes           int64
	Error                 string
	ActorID               *int64
	IdempotencyKey        *string
	CreatedAt             time.Time
	UpdatedAt             time.Time
	CompletedAt           *time.Time
}

type Session struct {
	ImpersonatorID       int64
	ExpectedPasswordHash string `json:"-"`
	IssuerToken          string `json:"-"`
	ID                   int64
	UserID               int64
	TokenID              string
	CSRFToken            string
	ExpiresAt            time.Time
	LastSeenAt           time.Time
	CreatedAt            time.Time
	RemoteAddr           string
	UserAgent            string
	Impersonate          bool
}

type AuthFactor struct {
	ID        int64
	UserID    int64
	Type      string
	Secret    *string
	PublicKey *string
	Enabled   bool
	CreatedAt time.Time
	UpdatedAt time.Time
}

type SFTPSetting struct {
	ID                     int64
	TenantID               int64
	PasswordAuthEnabled    bool
	LastPasswordRotationAt *time.Time
	UpdatedAt              time.Time
}

type SSHKey struct {
	ID          int64
	TenantID    int64
	Label       string
	KeyBody     string
	Fingerprint string
	CreatedAt   time.Time
}

type Site struct {
	DeploymentStatus string
	Runtime          string
	RuntimeVersion   string
	ID               int64
	TenantID         int64
	Name             string
	Path             string
	Metadata         string
	CreatedAt        time.Time
	UpdatedAt        time.Time
}

type Domain struct {
	ProofCheckedAt     int64
	ProofMissingSince  int64
	VerificationToken  string
	VerificationStatus string
	CheckedAt          int64
	ClaimExpiresAt     int64
	RoutingRevision    int64  `json:"-"`
	Routing            string `json:"-"`
	Settings           DomainRouting
	Verified           bool
	ID                 int64
	SiteID             int64
	Hostname           string
	DNSStatus          string
	Active             bool
	CreatedAt          time.Time
	UpdatedAt          time.Time
}

type EmailForwardRule struct {
	ID          int64
	TenantID    int64
	DomainID    *int64
	Source      string
	Destination string
	Enabled     bool
	CreatedAt   time.Time
	UpdatedAt   time.Time
}

type JobStatus string

const (
	JobPending   JobStatus = "pending"
	JobRunning   JobStatus = "running"
	JobSucceeded JobStatus = "succeeded"
	JobFailed    JobStatus = "failed"
	JobDead      JobStatus = "dead"
	JobCanceled  JobStatus = "canceled"
)

type Job struct {
	WorkerID            string `json:"-"`
	LeaseUntil          *time.Time
	IdempotencyKey      *string `json:"-"`
	ID                  int64
	Type                string
	Attempts            int
	MaxAttempts         int
	ActorID             int64
	TenantID            *int64
	NodeID              *int64
	PlacementGeneration *int64
	Payload             string
	Status              JobStatus
	NextRunAt           *time.Time
	StartedAt           *time.Time
	FinishedAt          *time.Time
	Error               *string
	CreatedAt           time.Time
	UpdatedAt           time.Time
}

type AuditAPIKey struct {
	ID     int64  `json:"id"`
	Prefix string `json:"prefix"`
}

type AuditLog struct {
	ViaAPIKey *AuditAPIKey `json:"via_api_key,omitempty"`
	IP        string
	UserAgent string
	RequestID string
	ID        int64
	ActorID   int64
	ActorRole Role
	TenantID  *int64
	Action    string
	Target    string
	Result    string
	Metadata  string
	CreatedAt time.Time
}

type FeatureToggle struct {
	ID          int64
	TenantID    int64
	FeatureName string
	Enabled     bool
	LimitValue  *int64
	CreatedAt   time.Time
	UpdatedAt   time.Time
}

type ResourceUsage struct {
	ID             int64
	TenantID       int64
	DiskBytes      int64
	DiskLimitBytes int64
	ContainerCount int
	MeasuredAt     time.Time
}

type Webhook struct {
	ID        int64
	TenantID  int64
	URL       string
	Events    string
	Secret    string
	Active    bool
	CreatedAt time.Time
	UpdatedAt time.Time
}

type BackupLog struct {
	ID        int64
	Type      string
	Path      string
	SizeBytes int64
	Status    string
	CreatedAt time.Time
}

type ManagedDatabase struct {
	QuotaBlockLimitMB int `json:"-"`
	LastJobID         int64
	LastError         string
	UsageBytes        int64
	Engine            string
	ID                int64
	TenantID          int64
	DBName            string
	SizeLimitMB       int
	Status            string
	CreatedAt         time.Time
	UpdatedAt         time.Time
}

type ManagedDatabaseUser struct {
	CredentialsResetRequired bool
	LastJobID                int64
	LastError                string
	RemoteCIDRs              string
	Engine                   string
	ID                       int64
	TenantID                 int64
	Username                 string
	Status                   string
	CreatedAt                time.Time
	UpdatedAt                time.Time
}

type ManagedDatabaseGrant struct {
	LastJobID  int64
	LastError  string
	Status     string
	ID         int64
	DatabaseID int64
	UserID     int64
	Privilege  string
	CreatedAt  time.Time
}

type MailcowDomain struct {
	ID                int64
	TenantID          int64
	DomainName        string
	MailcowActive     bool
	DNSProvider       string
	DNSToken          string `json:"-"`
	OwnershipOverride bool
	MaxMailboxes      int
	MaxAliases        int
	QuotaMB           int
	CreatedAt         time.Time
	UpdatedAt         time.Time
}

type PasswordResetToken struct {
	ID        int64
	UserID    int64
	Token     string
	ExpiresAt time.Time
	Used      bool
	CreatedAt time.Time
}

type RecoveryCode struct {
	ID        int64
	UserID    int64
	CodeHash  string
	Used      bool
	CreatedAt time.Time
}

type MailcowMailbox struct {
	CredentialsResetRequired bool
	ID                       int64
	TenantID                 int64
	MailcowDomainID          int64
	LocalPart                string
	DisplayName              string
	QuotaMB                  int
	Active                   bool
	CreatedAt                time.Time
	UpdatedAt                time.Time
}
