// Package staffauth is the second factor for staff accounts: an authenticator-app code (TOTP) turns a normal
// sign-in token into the short-lived "mfa" token that the admin RPCs require (see pkg/grpcmiddleware/staff.go).
package staffauth

import (
	"context"
	"errors"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"

	socialv1 "github.com/hivemind/backend/gen/social/v1"
	"github.com/hivemind/backend/pkg/grpcmiddleware"
	"github.com/hivemind/backend/pkg/security"
)

const (
	issuerName  = "HiveMind Admin"
	maxFailures = 5
	lockFor     = 15 * time.Minute
)

var (
	ErrNotStaff     = errors.New("staffauth: not a staff account")
	ErrNotEnrolled  = errors.New("staffauth: set up your authenticator first")
	ErrAlreadyEnrol = errors.New("staffauth: an authenticator is already set up; ask a super admin to reset it")
	ErrBadCode      = errors.New("staffauth: that code is not valid")
	ErrLocked       = errors.New("staffauth: too many wrong codes, try again in 15 minutes")
	errReplayedStep = ErrBadCode // a code already used counts as wrong
)

// TokenVerifier checks a Google ID token and returns the Google user id (pkg/oauth.Verifier).
type TokenVerifier interface {
	Verify(idToken string) (providerUserID, email string, err error)
}

type Service struct {
	google   TokenVerifier
	pool     *pgxpool.Pool
	sealer   *security.Sealer
	tokens   *security.TokenIssuer
	now      func() time.Time
	devCodes bool
}

func NewService(pool *pgxpool.Pool, sealer *security.Sealer, tokens *security.TokenIssuer) *Service {
	return &Service{pool: pool, sealer: sealer, tokens: tokens, now: time.Now}
}

// WithGoogle enables the staff sign-in step (needs the same Google Web client id as the app's sign-in).
func (s *Service) WithGoogle(v TokenVerifier) *Service {
	s.google = v
	return s
}

// WithDevCodes prints the current 6-digit code back to the caller (GetTotpStatus/EnrollTotp), so a developer
// doesn't need a real authenticator app. The caller must pass !cfg.Production() — never a value the DB or a
// request can influence, so this can't be switched on outside a genuine dev deployment.
func (s *Service) WithDevCodes(on bool) *Service {
	s.devCodes = on
	return s
}

var ErrSignInFailed = errors.New("staffauth: sign-in failed")

// SignIn verifies a Google ID token and returns a first-step token for an existing, active staff account.
// Unknown people, deactivated accounts and non-staff accounts all get the same answer, and nothing is created.
func (s *Service) SignIn(ctx context.Context, idToken string) (*socialv1.StaffSession, error) {
	if s.google == nil || idToken == "" {
		return nil, ErrSignInFailed
	}
	googleID, _, err := s.google.Verify(idToken)
	if err != nil {
		return nil, ErrSignInFailed
	}
	var userID, role string
	err = s.pool.QueryRow(ctx, `
		SELECT u.id::text, u.role::text FROM oauth_identities oi JOIN users u ON u.id = oi.user_id
		WHERE oi.provider = 'google' AND oi.provider_user_id = $1 AND u.status = 'active'`, googleID).Scan(&userID, &role)
	if err != nil || !grpcmiddleware.IsStaffRole(role) {
		return nil, ErrSignInFailed
	}
	tok, exp, err := s.tokens.Issue(userID, role)
	if err != nil {
		return nil, err
	}
	return &socialv1.StaffSession{AccessToken: tok, ExpiresAtUnix: exp.Unix(), Role: role, UserId: userID}, nil
}

// account reads the caller's current role and e-mail from the database (not the token): a demoted person
// must not be able to mint a fresh staff token.
func (s *Service) account(ctx context.Context, userID string) (role, email string, err error) {
	if err = s.pool.QueryRow(ctx, `SELECT role::text, email FROM users WHERE id = $1 AND status = 'active'`, userID).Scan(&role, &email); err != nil {
		return "", "", ErrNotStaff
	}
	if !grpcmiddleware.IsStaffRole(role) {
		return "", "", ErrNotStaff
	}
	return role, email, nil
}

func (s *Service) Status(ctx context.Context, userID string) (enrolled bool, role, email, devCode string, err error) {
	if role, email, err = s.account(ctx, userID); err != nil {
		return
	}
	var sealed *string
	if err = s.pool.QueryRow(ctx, `SELECT secret_enc FROM staff_totp WHERE user_id = $1 AND confirmed_at IS NOT NULL`, userID).Scan(&sealed); err != nil {
		if errors.Is(err, pgx.ErrNoRows) {
			err = nil // not enrolled: enrolled/devCode stay at their zero values
		}
		return
	}
	enrolled = true
	if s.devCodes && sealed != nil {
		devCode = s.currentCode(userID, *sealed)
	}
	return
}

// currentCode opens a sealed secret and returns the code an authenticator app would show right now ("" if the
// key can't open it — never a hard error, since this only ever feeds an optional dev convenience field).
func (s *Service) currentCode(userID, sealed string) string {
	secret, err := s.sealer.Open(sealed, userID)
	if err != nil {
		return ""
	}
	return security.TOTPCode(secret, s.now())
}

// Enroll creates (or replaces, while unconfirmed) the caller's authenticator secret.
func (s *Service) Enroll(ctx context.Context, userID string) (secret, uri, devCode string, err error) {
	_, email, err := s.account(ctx, userID)
	if err != nil {
		return "", "", "", err
	}
	if secret, err = security.NewTOTPSecret(); err != nil {
		return "", "", "", err
	}
	sealed, err := s.sealer.Seal(secret, userID)
	if err != nil {
		return "", "", "", err
	}
	tag, err := s.pool.Exec(ctx, `
		INSERT INTO staff_totp (user_id, secret_enc) VALUES ($1, $2)
		ON CONFLICT (user_id) DO UPDATE SET secret_enc = EXCLUDED.secret_enc, failed_attempts = 0, locked_until = NULL
		WHERE staff_totp.confirmed_at IS NULL`, userID, sealed)
	if err != nil {
		return "", "", "", err
	}
	if tag.RowsAffected() == 0 {
		return "", "", "", ErrAlreadyEnrol
	}
	if s.devCodes {
		devCode = security.TOTPCode(secret, s.now())
	}
	return secret, security.TOTPURI(issuerName, email, secret), devCode, nil
}

// Confirm finishes enrolment with a first valid code; Verify checks a code for an enrolled account. Both
// return the staff token.
func (s *Service) Confirm(ctx context.Context, userID, code string) (*socialv1.StaffSession, error) {
	return s.check(ctx, userID, code, false)
}

func (s *Service) Verify(ctx context.Context, userID, code string) (*socialv1.StaffSession, error) {
	return s.check(ctx, userID, code, true)
}

func (s *Service) check(ctx context.Context, userID, code string, mustBeEnrolled bool) (*socialv1.StaffSession, error) {
	role, _, err := s.account(ctx, userID)
	if err != nil {
		return nil, err
	}
	tx, err := s.pool.Begin(ctx)
	if err != nil {
		return nil, err
	}
	defer tx.Rollback(ctx)

	var sealed string
	var confirmed *time.Time
	var lastStep int64
	var locked *time.Time
	err = tx.QueryRow(ctx, `SELECT secret_enc, confirmed_at, last_used_step, locked_until FROM staff_totp WHERE user_id = $1 FOR UPDATE`, userID).
		Scan(&sealed, &confirmed, &lastStep, &locked)
	switch {
	case errors.Is(err, pgx.ErrNoRows), err == nil && mustBeEnrolled && confirmed == nil:
		return nil, ErrNotEnrolled
	case err != nil:
		return nil, err
	case !mustBeEnrolled && confirmed != nil:
		return nil, ErrAlreadyEnrol
	}
	now := s.now()
	if locked != nil && locked.After(now) {
		return nil, ErrLocked
	}
	secret, err := s.sealer.Open(sealed, userID)
	if err != nil {
		return nil, err
	}
	step, ok := security.VerifyTOTP(secret, code, now)
	if !ok || step <= lastStep {
		// count the failure even though we are about to report an error: commit it explicitly
		if _, err := tx.Exec(ctx, `
			UPDATE staff_totp SET
			  locked_until = CASE WHEN failed_attempts + 1 >= $2 THEN $3::timestamptz ELSE locked_until END,
			  failed_attempts = CASE WHEN failed_attempts + 1 >= $2 THEN 0 ELSE failed_attempts + 1 END
			WHERE user_id = $1`, userID, maxFailures, now.Add(lockFor)); err != nil {
			return nil, err
		}
		if err := tx.Commit(ctx); err != nil {
			return nil, err
		}
		return nil, ErrBadCode
	}
	if _, err := tx.Exec(ctx, `
		UPDATE staff_totp SET last_used_step = $2, failed_attempts = 0, locked_until = NULL,
		       confirmed_at = COALESCE(confirmed_at, $3) WHERE user_id = $1`, userID, step, now); err != nil {
		return nil, err
	}
	if err := tx.Commit(ctx); err != nil {
		return nil, err
	}
	tok, exp, err := s.tokens.IssueStaff(userID, role)
	if err != nil {
		return nil, err
	}
	return &socialv1.StaffSession{AccessToken: tok, ExpiresAtUnix: exp.Unix(), Role: role, UserId: userID}, nil
}

// Reset removes someone's authenticator (a super admin does this when a phone is lost); they enrol again next sign-in.
func Reset(ctx context.Context, pool *pgxpool.Pool, userID string) error {
	_, err := pool.Exec(ctx, `DELETE FROM staff_totp WHERE user_id = $1`, userID)
	return err
}

type Handler struct {
	socialv1.UnimplementedStaffAuthServiceServer
	svc *Service
}

func NewHandler(svc *Service) *Handler { return &Handler{svc: svc} }

func (h *Handler) SignInWithGoogle(ctx context.Context, req *socialv1.StaffSignInRequest) (*socialv1.StaffSession, error) {
	s, err := h.svc.SignIn(ctx, req.GetIdToken())
	if err != nil {
		if errors.Is(err, ErrSignInFailed) {
			return nil, status.Error(codes.PermissionDenied, "this Google account isn't a HiveMind staff account")
		}
		return nil, status.Error(codes.Internal, "sign-in failed")
	}
	return s, nil
}

func (h *Handler) GetTotpStatus(ctx context.Context, _ *socialv1.GetTotpStatusRequest) (*socialv1.TotpStatus, error) {
	uid, ok := grpcmiddleware.UserIDFromContext(ctx)
	if !ok {
		return nil, status.Error(codes.Unauthenticated, "auth required")
	}
	enrolled, role, email, devCode, err := h.svc.Status(ctx, uid)
	if err != nil {
		return nil, mapErr(err)
	}
	return &socialv1.TotpStatus{Enrolled: enrolled, Role: role, Email: email, Permissions: grpcmiddleware.PermissionsOf(role), DevCode: devCode}, nil
}

func (h *Handler) EnrollTotp(ctx context.Context, _ *socialv1.EnrollTotpRequest) (*socialv1.EnrollTotpResponse, error) {
	uid, ok := grpcmiddleware.UserIDFromContext(ctx)
	if !ok {
		return nil, status.Error(codes.Unauthenticated, "auth required")
	}
	secret, uri, devCode, err := h.svc.Enroll(ctx, uid)
	if err != nil {
		return nil, mapErr(err)
	}
	return &socialv1.EnrollTotpResponse{Secret: secret, OtpauthUri: uri, DevCode: devCode}, nil
}

func (h *Handler) ConfirmTotp(ctx context.Context, req *socialv1.TotpCodeRequest) (*socialv1.StaffSession, error) {
	uid, ok := grpcmiddleware.UserIDFromContext(ctx)
	if !ok {
		return nil, status.Error(codes.Unauthenticated, "auth required")
	}
	s, err := h.svc.Confirm(ctx, uid, req.GetCode())
	if err != nil {
		return nil, mapErr(err)
	}
	return s, nil
}

func (h *Handler) VerifyTotp(ctx context.Context, req *socialv1.TotpCodeRequest) (*socialv1.StaffSession, error) {
	uid, ok := grpcmiddleware.UserIDFromContext(ctx)
	if !ok {
		return nil, status.Error(codes.Unauthenticated, "auth required")
	}
	s, err := h.svc.Verify(ctx, uid, req.GetCode())
	if err != nil {
		return nil, mapErr(err)
	}
	return s, nil
}

func mapErr(err error) error {
	switch {
	case errors.Is(err, ErrNotStaff):
		return status.Error(codes.PermissionDenied, "staff only")
	case errors.Is(err, ErrNotEnrolled), errors.Is(err, ErrAlreadyEnrol):
		return status.Error(codes.FailedPrecondition, err.Error())
	case errors.Is(err, ErrBadCode):
		return status.Error(codes.InvalidArgument, "that code is not valid")
	case errors.Is(err, ErrLocked):
		return status.Error(codes.ResourceExhausted, err.Error())
	default:
		return status.Error(codes.Internal, "two-factor check failed")
	}
}
