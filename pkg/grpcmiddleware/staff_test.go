package grpcmiddleware

import (
	"bytes"
	"context"
	"log/slog"
	"strings"
	"testing"
	"time"

	"google.golang.org/grpc"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/metadata"
	"google.golang.org/grpc/status"

	socialv1 "github.com/hivemind/backend/gen/social/v1"
	"github.com/hivemind/backend/pkg/security"
)

var testIssuer = security.NewTokenIssuer("test-secret-test-secret-test-secret", time.Hour)

// Every RPC of AdminService must sit in the permission table, or any signed-in user could call it.
func TestEveryAdminRPCHasAPermission(t *testing.T) {
	for _, m := range socialv1.AdminService_ServiceDesc.Methods {
		full := "/" + socialv1.AdminService_ServiceDesc.ServiceName + "/" + m.MethodName
		if PermissionFor(full) == "" {
			t.Errorf("%s is not in methodPermission: it would be open to every user", full)
		}
	}
}

func TestRolesSeeOnlyTheirOwnRPCs(t *testing.T) {
	roles := []string{"user", "host", "moderator", "support", "finance", "city_ops", "admin", "super_admin"}
	for _, m := range StaffMethods() {
		perm := PermissionFor(m)
		for _, role := range roles {
			err := callAs(t, testIssuer, role, m)
			want := RoleHas(role, perm)
			if want && err != nil {
				t.Errorf("%s should be allowed to call %s: %v", role, m, err)
			}
			if !want && status.Code(err) != codes.PermissionDenied {
				t.Errorf("%s must be refused %s, got %v", role, m, err)
			}
		}
	}
}

func TestKeyBoundaries(t *testing.T) {
	cases := []struct {
		role, perm string
		ok         bool
	}{
		{"moderator", PermFinanceRefund, false}, // a moderator can't refund
		{"support", PermFinanceRefund, false},
		{"finance", PermFinanceRefund, true},
		{"finance", PermCases, false},
		{"city_ops", PermUsersRead, false},
		{"admin", PermStaffManage, false}, // only super_admin manages staff
		{"super_admin", PermStaffManage, true},
		{"user", PermDashboard, false},
	}
	for _, c := range cases {
		if RoleHas(c.role, c.perm) != c.ok {
			t.Errorf("RoleHas(%s, %s) should be %v", c.role, c.perm, c.ok)
		}
	}
}

func TestStaffNeedTwoFactorForTheAdminSurface(t *testing.T) {
	m := "/social.v1.PaymentService/RefundPayment"
	err := callWith(t, testIssuer, "admin", m, false)
	if status.Code(err) != codes.PermissionDenied {
		t.Fatalf("a staff token without two-factor must be refused, got %v", err)
	}
	if err := callWith(t, testIssuer, "admin", m, true); err != nil {
		t.Fatalf("with two-factor it passes: %v", err)
	}
}

func TestTwoFactorRPCsAreForStaffOnlyButNeedNoTwoFactor(t *testing.T) {
	m := "/social.v1.StaffAuthService/VerifyTotp"
	if err := callWith(t, testIssuer, "finance", m, false); err != nil {
		t.Errorf("staff must be able to enter their code before they have two-factor: %v", err)
	}
	if err := callWith(t, testIssuer, "user", m, false); status.Code(err) != codes.PermissionDenied {
		t.Errorf("a normal user must be refused: %v", err)
	}
}

func TestTokensCarryIssuerAudienceAndUniqueID(t *testing.T) {
	a, _, _ := testIssuer.Issue("u", "user")
	b, _, _ := testIssuer.Issue("u", "user")
	ca, err := testIssuer.Verify(a)
	if err != nil {
		t.Fatal(err)
	}
	cb, _ := testIssuer.Verify(b)
	if ca.Issuer == "" || len(ca.Audience) != 1 || ca.ID == "" || ca.ID == cb.ID {
		t.Fatalf("claims: %+v / %+v", ca.RegisteredClaims, cb.RegisteredClaims)
	}
}

func TestDemotedStaffTokenStopsWorking(t *testing.T) {
	role := "admin"
	itc := ActiveUserInterceptor(func(context.Context, string) (AccountState, error) {
		return AccountState{Active: true, Adult: true, Agreed: true, Role: role}, nil
	}, 0)
	ok := func(context.Context, any) (any, error) { return "ok", nil }
	info := &grpc.UnaryServerInfo{FullMethod: "/social.v1.AdminService/ListUsersAdmin"}
	ctx := WithIdentity(context.Background(), "u", "admin", true)
	if _, err := itc(ctx, nil, info, ok); err != nil {
		t.Fatalf("still an admin: %v", err)
	}
	role = "user" // demoted in the database; the 8-hour token still says admin
	if _, err := itc(ctx, nil, info, ok); status.Code(err) != codes.Unauthenticated {
		t.Fatalf("a demoted admin's token must stop working, got %v", err)
	}
	// ordinary calls are unaffected by role drift
	if _, err := itc(ctx, nil, &grpc.UnaryServerInfo{FullMethod: "/social.v1.PlanService/GetPlan"}, ok); err != nil {
		t.Fatalf("normal RPCs: %v", err)
	}
}

func TestStaffAreNotStoppedByTheAgeOrTermsGate(t *testing.T) {
	itc := ActiveUserInterceptor(func(context.Context, string) (AccountState, error) {
		return AccountState{Active: true, Role: "moderator"}, nil // no birthday, no terms
	}, time.Minute)
	ok := func(context.Context, any) (any, error) { return "ok", nil }
	ctx := WithIdentity(context.Background(), "u", "moderator", true)
	if _, err := itc(ctx, nil, &grpc.UnaryServerInfo{FullMethod: "/social.v1.AdminService/ListCasesAdmin"}, ok); err != nil {
		t.Fatalf("staff work isn't blocked by their own missing birthday: %v", err)
	}
	if _, err := itc(ctx, nil, &grpc.UnaryServerInfo{FullMethod: "/social.v1.PlanService/GetPlan"}, ok); status.Code(err) != codes.FailedPrecondition {
		t.Fatalf("but ordinary app calls still are: %v", err)
	}
}

func TestLoggingRecordsRequestIDAndUser(t *testing.T) {
	var buf bytes.Buffer
	logger := slog.New(slog.NewJSONHandler(&buf, nil))
	log := LoggingUnaryInterceptor(logger)
	auth := AuthUnaryInterceptor(testIssuer)
	tok, _, _ := testIssuer.Issue("user-77", "user")
	ctx := metadata.NewIncomingContext(context.Background(), metadata.Pairs("authorization", tok, "x-request-id", "req-abc"))
	info := &grpc.UnaryServerInfo{FullMethod: "/social.v1.PlanService/GetPlan"}
	log(ctx, nil, info, func(ctx context.Context, req any) (any, error) {
		return auth(ctx, req, info, func(context.Context, any) (any, error) { return "ok", nil })
	})
	line := buf.String()
	for _, want := range []string{`"request_id":"req-abc"`, `"user_id":"user-77"`, `"code":"OK"`, `"method":"/social.v1.PlanService/GetPlan"`} {
		if !strings.Contains(line, want) {
			t.Errorf("log line should contain %s: %s", want, line)
		}
	}
}

func TestPermissionsOfMatchesRoleHas(t *testing.T) {
	if got := PermissionsOf("support"); len(got) == 0 || RoleHas("support", PermFinanceRefund) {
		t.Fatalf("support: %v", got)
	}
	for _, p := range PermissionsOf("finance") {
		if !RoleHas("finance", p) {
			t.Errorf("finance is listed %s but doesn't hold it", p)
		}
	}
	if len(PermissionsOf("user")) != 0 {
		t.Error("a normal user holds nothing")
	}
	if len(PermissionsOf("super_admin")) <= len(PermissionsOf("admin")) {
		t.Error("super admin holds staff.manage on top of admin")
	}
}
