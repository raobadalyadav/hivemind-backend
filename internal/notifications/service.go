package notifications

import (
	"context"
	"errors"
	"log/slog"
	"slices"
	"time"

	"github.com/google/uuid"
)

var ErrInvalidInput = errors.New("notifications: invalid input")

const defaultPageSize = 30

// EmailSender/PushSender are satisfied by *email.Client/*push.Client (wired
// in cmd/api and cmd/worker's main.go) — declared here, not imported
// concrete types, so this package doesn't depend on pkg/email or pkg/push
// directly. Either may be nil (credentials not configured), in which case
// that channel's dispatch is skipped and logged, not treated as an error —
// same graceful-degradation pattern as the OAuth verifiers.
type EmailSender interface {
	Send(ctx context.Context, to, subject, htmlBody string) error
}

type PushSender interface {
	Send(ctx context.Context, deviceToken, title, body string, data map[string]string) error
}

type Service struct {
	repo   *Repository
	email  EmailSender
	push   PushSender
	logger *slog.Logger
}

func NewService(repo *Repository, emailSender EmailSender, pushSender PushSender, logger *slog.Logger) *Service {
	return &Service{repo: repo, email: emailSender, push: pushSender, logger: logger}
}

// SendNotification persists the notification, then dispatches it through
// the real channel (email via Resend, push via FCM) — dispatch failures
// don't fail the call, they're recorded on the row via delivery_status so a
// bad push token doesn't take down the whole request.
func (s *Service) SendNotification(ctx context.Context, n *Notification) (*Notification, error) {
	if n.UserID == "" || n.Title == "" {
		return nil, ErrInvalidInput
	}
	created, err := s.repo.Create(ctx, n)
	if err != nil {
		return nil, err
	}
	switch created.Channel {
	case "email":
		s.dispatchEmail(ctx, created)
	case "push":
		s.dispatchPush(ctx, created)
	default: // in_app: no external dispatch, client polls ListNotifications
	}
	return created, nil
}

func (s *Service) dispatchEmail(ctx context.Context, n *Notification) {
	if s.email == nil {
		s.logger.Warn("email sender not configured, skipping delivery", "notification_id", n.ID)
		return
	}
	_, emailEnabled, err := s.repo.GetPreferences(ctx, n.UserID)
	if err != nil {
		s.logger.Error("load notification preferences", "error", err)
		return
	}
	if !emailEnabled {
		return
	}

	to, err := s.repo.GetUserEmail(ctx, n.UserID)
	if err != nil || to == "" {
		s.markDelivery(ctx, n.ID, "failed", "no email address on file")
		return
	}
	if err := s.email.Send(ctx, to, n.Title, n.Body); err != nil {
		s.markDelivery(ctx, n.ID, "failed", err.Error())
		return
	}
	s.markDelivery(ctx, n.ID, "sent", "")
}

func (s *Service) dispatchPush(ctx context.Context, n *Notification) {
	if s.push == nil {
		s.logger.Warn("push sender not configured, skipping delivery", "notification_id", n.ID)
		return
	}
	pushEnabled, _, err := s.repo.GetPreferences(ctx, n.UserID)
	if err != nil {
		s.logger.Error("load notification preferences", "error", err)
		return
	}
	if !pushEnabled {
		return
	}

	tokens, err := s.repo.ListDevicePushTokens(ctx, n.UserID)
	if err != nil {
		s.markDelivery(ctx, n.ID, "failed", err.Error())
		return
	}
	if len(tokens) == 0 {
		s.markDelivery(ctx, n.ID, "failed", "no registered device")
		return
	}

	// Best-effort across every registered device — one dead token doesn't
	// block delivery to the user's other devices.
	var lastErr error
	sentAny := false
	for _, token := range tokens {
		if err := s.push.Send(ctx, token, n.Title, n.Body, map[string]string{"deep_link": n.DeepLink}); err != nil {
			var dead interface{ DeadToken() bool }
			if errors.As(err, &dead) && dead.DeadToken() {
				if derr := s.repo.DeleteDeviceToken(ctx, token); derr != nil { // stop paying for sends that can't arrive
					s.logger.Error("drop dead push token", "error", derr)
				}
			}
			lastErr = err
			continue
		}
		sentAny = true
	}
	if sentAny {
		s.markDelivery(ctx, n.ID, "sent", "")
		return
	}
	errMsg := ""
	if lastErr != nil {
		errMsg = lastErr.Error()
	}
	s.markDelivery(ctx, n.ID, "failed", errMsg)
}

func (s *Service) markDelivery(ctx context.Context, notificationID, status, errMsg string) {
	if err := s.repo.MarkDelivery(ctx, notificationID, status, errMsg); err != nil {
		s.logger.Error("mark notification delivery", "error", err)
	}
}

// ListNotifications returns one page (newest first) and the cursor for the next
// one ("" when this is the last). pageToken is the previous page's cursor.
func (s *Service) ListNotifications(ctx context.Context, userID, pageToken string) ([]*Notification, string, error) {
	if userID == "" {
		return nil, "", ErrInvalidInput
	}
	var before time.Time
	if pageToken != "" {
		t, err := time.Parse(time.RFC3339Nano, pageToken)
		if err != nil {
			return nil, "", ErrInvalidInput
		}
		before = t
	}
	list, err := s.repo.ListForUser(ctx, userID, defaultPageSize+1, before)
	if err != nil {
		return nil, "", err
	}
	next := ""
	if len(list) > defaultPageSize {
		list = list[:defaultPageSize]
		next = list[len(list)-1].CreatedAt.UTC().Format(time.RFC3339Nano)
	}
	return list, next, nil
}

func (s *Service) MarkRead(ctx context.Context, userID string, ids []string, all bool) (int, error) {
	if userID == "" {
		return 0, ErrInvalidInput
	}
	for _, id := range ids {
		if _, err := uuid.Parse(id); err != nil {
			return 0, ErrInvalidInput
		}
	}
	return s.repo.MarkRead(ctx, userID, ids, all)
}

func (s *Service) UnreadCount(ctx context.Context, userID string) (int, error) {
	if userID == "" {
		return 0, ErrInvalidInput
	}
	return s.repo.UnreadCount(ctx, userID)
}

// SetMuted replaces the muted categories; unknown ones are rejected.
func (s *Service) SetMuted(ctx context.Context, userID string, muted []string) error {
	if userID == "" {
		return ErrInvalidInput
	}
	for _, m := range muted {
		if !slices.Contains(Categories, m) {
			return ErrInvalidInput
		}
	}
	return s.repo.SetMutedCategories(ctx, userID, muted)
}

func (s *Service) MutedCategories(ctx context.Context, userID string) ([]string, error) {
	return s.repo.MutedCategories(ctx, userID)
}

func (s *Service) UpdatePreferences(ctx context.Context, userID string, pushEnabled, emailEnabled bool, quietStart, quietEnd string) error {
	if userID == "" {
		return ErrInvalidInput
	}
	return s.repo.UpsertPreferences(ctx, userID, pushEnabled, emailEnabled, quietStart, quietEnd)
}

// GetPreferences: current settings for the Settings screen.
func (s *Service) GetPreferences(ctx context.Context, userID string) (push, email bool, quietStart, quietEnd string, err error) {
	if userID == "" {
		return false, false, "", "", ErrInvalidInput
	}
	return s.repo.Preferences(ctx, userID)
}
