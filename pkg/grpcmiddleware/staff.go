package grpcmiddleware

import (
	"context"
	"sort"
)

// Permissions are what staff can do; roles are bundles of them and every admin RPC names the one it needs.
// Adding an RPC to the admin surface means adding one line to methodPermission (a test fails until you do).
const (
	PermDashboard       = "dashboard.read"
	PermUsersRead       = "users.read"
	PermUsersManage     = "users.manage" // suspend / unsuspend / ban
	PermUsersExport     = "users.export" // a person's data-access request
	PermStaffManage     = "staff.manage" // roles, two-factor resets
	PermPlansReview     = "plans.review"
	PermBookingsRead    = "bookings.read"
	PermBookingOverride = "bookings.override"
	PermFinanceRead     = "finance.read"
	PermFinanceRefund   = "finance.refund"
	PermFinancePayout   = "finance.payout"
	PermCreditGrant     = "credit.grant"
	PermCoupons         = "coupons.manage"
	PermHostsReview     = "hosts.review"
	PermCases           = "moderation.cases"
	PermAppeals         = "moderation.appeals"
	PermSanctions       = "moderation.sanction"
	PermVerification    = "verification.review"
	PermSOS             = "sos.manage"
	PermCities          = "cities.manage"
	PermEvents          = "events.manage"
	PermVenues          = "venues.manage"
	PermNotify          = "notifications.send"
	PermAudit           = "audit.read"
)

func set(p ...string) map[string]bool {
	m := make(map[string]bool, len(p))
	for _, x := range p {
		m[x] = true
	}
	return m
}

// rolePermissions: super_admin holds everything (checked separately); admin everything except staff management.
var rolePermissions = map[string]map[string]bool{
	"admin": set(PermDashboard, PermUsersRead, PermUsersManage, PermUsersExport, PermPlansReview, PermBookingsRead, PermBookingOverride,
		PermFinanceRead, PermFinanceRefund, PermFinancePayout, PermCreditGrant, PermCoupons, PermHostsReview, PermCases, PermAppeals,
		PermSanctions, PermVerification, PermSOS, PermCities, PermEvents, PermVenues, PermNotify, PermAudit),
	"moderator": set(PermDashboard, PermUsersRead, PermPlansReview, PermCases, PermAppeals, PermSanctions, PermVerification, PermSOS),
	"support":   set(PermDashboard, PermUsersRead, PermUsersExport, PermBookingsRead, PermFinanceRead, PermSOS),
	"finance":   set(PermDashboard, PermUsersRead, PermBookingsRead, PermFinanceRead, PermFinanceRefund, PermFinancePayout, PermCreditGrant, PermCoupons),
	"city_ops":  set(PermDashboard, PermPlansReview, PermHostsReview, PermCities, PermEvents, PermVenues),
}

// methodPermission is the authorization table of the whole staff surface (full gRPC method name → permission).
var methodPermission = map[string]string{
	"/social.v1.AdminService/ListUsers":                PermUsersRead,
	"/social.v1.AdminService/ListUsersAdmin":           PermUsersRead,
	"/social.v1.AdminService/GetUserAdmin":             PermUsersRead,
	"/social.v1.AdminService/SuspendUser":              PermUsersManage,
	"/social.v1.AdminService/SetUserStatus":            PermUsersManage,
	"/social.v1.AdminService/SetUserRole":              PermStaffManage,
	"/social.v1.AdminService/ListStaff":                PermStaffManage,
	"/social.v1.AdminService/ResetStaffTotp":           PermStaffManage,
	"/social.v1.AdminService/ExportUserData":           PermUsersExport,
	"/social.v1.AdminService/ListReports":              PermCases,
	"/social.v1.AdminService/ListCasesAdmin":           PermCases,
	"/social.v1.ModerationService/ResolveCase":         PermCases,
	"/social.v1.AdminService/ListAppeals":              PermAppeals,
	"/social.v1.AdminService/DecideAppeal":             PermAppeals,
	"/social.v1.AdminService/IssueSanction":            PermSanctions,
	"/social.v1.AdminService/RevokeSanction":           PermSanctions,
	"/social.v1.AdminService/OverrideBookingStatus":    PermBookingOverride,
	"/social.v1.AdminService/ListBookingsAdmin":        PermBookingsRead,
	"/social.v1.AdminService/GetDashboardStats":        PermDashboard,
	"/social.v1.AdminService/ListPlansAdmin":           PermPlansReview,
	"/social.v1.AdminService/ReviewPlan":               PermPlansReview,
	"/social.v1.AdminService/CancelPlanAdmin":          PermPlansReview,
	"/social.v1.AdminService/ListHostApplications":     PermHostsReview,
	"/social.v1.AdminService/ApproveHost":              PermHostsReview,
	"/social.v1.AdminService/RejectHost":               PermHostsReview,
	"/social.v1.AdminService/ListPaymentsAdmin":        PermFinanceRead,
	"/social.v1.AdminService/ListRefundsAdmin":         PermFinanceRead,
	"/social.v1.AdminService/ListPayoutsAdmin":         PermFinanceRead,
	"/social.v1.AdminService/ListDisputesAdmin":        PermFinanceRead,
	"/social.v1.AdminService/ReconciliationSummary":    PermFinanceRead,
	"/social.v1.PaymentService/RefundPayment":          PermFinanceRefund, // moves money (the worker refunds cancelled bookings internally, not via this RPC)
	"/social.v1.AdminService/MarkPayoutProcessed":      PermFinancePayout,
	"/social.v1.AdminService/MarkPayoutFailed":         PermFinancePayout,
	"/social.v1.AdminService/AdminGrantCredit":         PermCreditGrant,
	"/social.v1.AdminService/CreateCoupon":             PermCoupons,
	"/social.v1.AdminService/ListCoupons":              PermCoupons,
	"/social.v1.AdminService/DeactivateCoupon":         PermCoupons,
	"/social.v1.AdminService/CreateCity":               PermCities,
	"/social.v1.AdminService/UpdateCityStatus":         PermCities,
	"/social.v1.AdminService/AdminListCities":          PermCities,
	"/social.v1.AdminService/CreateExternalEvent":      PermEvents,
	"/social.v1.AdminService/DeactivateExternalEvent":  PermEvents,
	"/social.v1.AdminService/AdminListExternalEvents":  PermEvents,
	"/social.v1.AdminService/AdminListVenues":          PermVenues,
	"/social.v1.AdminService/DeactivateVenue":          PermVenues,
	"/social.v1.AdminService/ListVerificationRequests": PermVerification,
	"/social.v1.AdminService/ReviewVerification":       PermVerification,
	"/social.v1.AdminService/ListSOSEvents":            PermSOS,
	"/social.v1.AdminService/AcknowledgeSOSEvent":      PermSOS,
	"/social.v1.NotificationService/SendNotification":  PermNotify,
	"/social.v1.AdminService/ListAuditLogs":            PermAudit,
}

// staffAuthMethods are the two-factor RPCs: any staff role may call them, before it has passed two-factor.
var staffAuthMethods = map[string]bool{
	"/social.v1.StaffAuthService/GetTotpStatus": true,
	"/social.v1.StaffAuthService/EnrollTotp":    true,
	"/social.v1.StaffAuthService/ConfirmTotp":   true,
	"/social.v1.StaffAuthService/VerifyTotp":    true,
}

// IsStaffRole reports whether the role belongs to a staff member at all.
func IsStaffRole(role string) bool {
	_, ok := rolePermissions[role]
	return ok || role == "super_admin"
}

// RoleHas reports whether a role holds a permission (super_admin holds all of them).
func RoleHas(role, perm string) bool {
	return role == "super_admin" || rolePermissions[role][perm]
}

// StaffCan is the check for handlers that serve both people and staff (owner-or-staff): the caller must hold
// the permission and must have passed two-factor on this token.
func StaffCan(ctx context.Context, perm string) bool {
	role, _ := RoleFromContext(ctx)
	mfa, _ := ctx.Value(mfaContextKey).(bool)
	return mfa && RoleHas(role, perm)
}

// PermissionsOf lists what a role may do, sorted (the admin panel asks for it instead of keeping its own copy).
func PermissionsOf(role string) []string {
	all := map[string]bool{}
	for _, p := range methodPermission {
		all[p] = true
	}
	var out []string
	for p := range all {
		if RoleHas(role, p) {
			out = append(out, p)
		}
	}
	sort.Strings(out)
	return out
}

// PermissionFor returns the permission an RPC needs ("" when it is not a staff RPC).
func PermissionFor(method string) string { return methodPermission[method] }

// StaffMethods lists every RPC on the staff surface (used by tests to keep the table complete).
func StaffMethods() []string {
	out := make([]string, 0, len(methodPermission))
	for m := range methodPermission {
		out = append(out, m)
	}
	return out
}
