package host

import (
	"context"
	"errors"
	"log/slog"
	"regexp"
	"strings"
)

var (
	ErrInvalidInput    = errors.New("host: invalid input")
	ErrHostNotApproved = errors.New("host: payout account is not active")
	ErrNoPayoutBalance = errors.New("host: no payable balance")
)

// Commission per PRD §21: 15% flat, 10% for hosts holding the business_pro
// entitlement. A Go const, not a DB-configurable rate table — nothing has
// asked for per-host rates yet.
const (
	commissionRate         = 0.15
	businessCommissionRate = 0.10
	businessEntitlementKey = "business_pro"
)

// EntitlementChecker is satisfied by *subscriptions.Service (wired in
// cmd/api/main.go) — RequestPayout uses it to look up the host's
// commission tier without importing internal/subscriptions concretely.
type EntitlementChecker interface {
	HasEntitlement(ctx context.Context, userID, key string) (bool, error)
}

type Service struct {
	repo         *Repository
	entitlements EntitlementChecker
	gateway      PayoutGateway
	logger       *slog.Logger
}

func NewService(repo *Repository, entitlements EntitlementChecker) *Service {
	return &Service{repo: repo, entitlements: entitlements}
}

var (
	bankAccountRe = regexp.MustCompile(`^[0-9]{9,18}$`)
	ifscRe        = regexp.MustCompile(`^[A-Z]{4}0[A-Z0-9]{6}$`)
	panRe         = regexp.MustCompile(`^[A-Z]{5}[0-9]{4}[A-Z]$`)
)

// ErrBadBankDetails names which field is wrong, so the app can say so.
type ErrBadBankDetails struct{ Field string }

func (e ErrBadBankDetails) Error() string { return "host: " + e.Field + " doesn't look right" }

// ApplyForHost validates the payout details (account number, IFSC, optional PAN) before they are sealed and stored.
func (s *Service) ApplyForHost(ctx context.Context, hostID, idDocumentURL, bankAccountNumber, bankIFSC, pan string) (*PayoutAccount, error) {
	if hostID == "" || idDocumentURL == "" {
		return nil, ErrInvalidInput
	}
	acct := strings.ReplaceAll(strings.TrimSpace(bankAccountNumber), " ", "")
	ifsc := strings.ToUpper(strings.TrimSpace(bankIFSC))
	pan = strings.ToUpper(strings.TrimSpace(pan))
	switch {
	case !bankAccountRe.MatchString(acct):
		return nil, ErrBadBankDetails{"bank account number"}
	case !ifscRe.MatchString(ifsc):
		return nil, ErrBadBankDetails{"IFSC code"}
	case pan != "" && !panRe.MatchString(pan):
		return nil, ErrBadBankDetails{"PAN"}
	}
	return s.repo.ApplyForHost(ctx, hostID, idDocumentURL, acct, ifsc, pan)
}

func (s *Service) GetHostStatus(ctx context.Context, hostID string) (*PayoutAccount, error) {
	if hostID == "" {
		return nil, ErrInvalidInput
	}
	return s.repo.GetPayoutAccountByHostID(ctx, hostID)
}

// RequestPayout computes the payable balance server-side — never trusts a
// client-supplied amount. No real bank-transfer call is made here: the
// payout row is recorded, and admin.MarkPayoutProcessed is what an
// operator calls once money has actually moved — same non-goal already
// established for subscriptions.Subscribe (trusted receipt, no real
// Apple/Google verification call).
func (s *Service) RequestPayout(ctx context.Context, hostID string) (*Payout, error) {
	if hostID == "" {
		return nil, ErrInvalidInput
	}
	rate := commissionRate
	if s.entitlements != nil {
		if ok, _ := s.entitlements.HasEntitlement(ctx, hostID, businessEntitlementKey); ok {
			rate = businessCommissionRate
		}
	}
	return s.repo.RequestPayoutLocked(ctx, hostID, rate)
}

func (s *Service) ListPayouts(ctx context.Context, hostID string) ([]*Payout, error) {
	if hostID == "" {
		return nil, ErrInvalidInput
	}
	return s.repo.ListPayouts(ctx, hostID, 50)
}

func (s *Service) GetHostDashboard(ctx context.Context, hostID string) (*Dashboard, error) {
	if hostID == "" {
		return nil, ErrInvalidInput
	}
	return s.repo.GetDashboard(ctx, hostID)
}
