// Package grpcmiddleware provides the shared unary interceptor chain (auth,
// logging, recovery) applied uniformly in cmd/api/main.go — auth is verified
// once here, not re-implemented per service.
package grpcmiddleware

import (
	"context"

	"google.golang.org/grpc"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/metadata"
	"google.golang.org/grpc/status"

	"github.com/hivemind/backend/pkg/security"
)

type contextKey string

const (
	userIDContextKey contextKey = "user_id"
	roleContextKey   contextKey = "role"
	mfaContextKey    contextKey = "mfa"
)

// publicMethods lists full gRPC method names (service/Method) that don't require a token.
var publicMethods = map[string]bool{
	"/social.v1.AuthService/SignInWithGoogle":       true,
	"/social.v1.AuthService/SignInWithApple":        true,
	"/social.v1.AuthService/RefreshToken":           true,
	"/social.v1.AuthService/RequestAccountRecovery": true,
	"/social.v1.AuthService/RecoverAccount":         true,
	"/social.v1.StaffAuthService/SignInWithGoogle":  true,
	"/grpc.health.v1.Health/Check":                  true,
	"/grpc.health.v1.Health/Watch":                  true,
}

// IsAdminRole reports whether a role is admin or super_admin (handlers use it for admin-or-owner checks; the
// finer-grained staff roles are handled by RoleHas / StaffCan in staff.go).
func IsAdminRole(role string) bool { return role == "admin" || role == "super_admin" }

func UserIDFromContext(ctx context.Context) (string, bool) {
	id, ok := ctx.Value(userIDContextKey).(string)
	return id, ok
}

func RoleFromContext(ctx context.Context) (string, bool) {
	role, ok := ctx.Value(roleContextKey).(string)
	return role, ok
}

func AuthUnaryInterceptor(issuer *security.TokenIssuer) grpc.UnaryServerInterceptor {
	return func(ctx context.Context, req interface{}, info *grpc.UnaryServerInfo, handler grpc.UnaryHandler) (interface{}, error) {
		if publicMethods[info.FullMethod] {
			return handler(ctx, req)
		}

		md, ok := metadata.FromIncomingContext(ctx)
		if !ok {
			return nil, status.Error(codes.Unauthenticated, "missing metadata")
		}
		tokens := md.Get("authorization")
		if len(tokens) == 0 {
			return nil, status.Error(codes.Unauthenticated, "missing authorization token")
		}

		claims, err := issuer.Verify(tokens[0])
		if err != nil {
			return nil, status.Error(codes.Unauthenticated, "invalid token")
		}

		if perm, staff := methodPermission[info.FullMethod]; staff {
			if !RoleHas(claims.Role, perm) {
				return nil, status.Error(codes.PermissionDenied, "your role can't do this")
			}
			if !claims.MFA {
				return nil, status.Error(codes.PermissionDenied, "two-factor verification required")
			}
		} else if staffAuthMethods[info.FullMethod] && !IsStaffRole(claims.Role) {
			return nil, status.Error(codes.PermissionDenied, "staff only")
		}

		noteUser(ctx, claims.UserID)
		ctx = context.WithValue(ctx, userIDContextKey, claims.UserID)
		ctx = context.WithValue(ctx, roleContextKey, claims.Role)
		ctx = context.WithValue(ctx, mfaContextKey, claims.MFA)
		return handler(ctx, req)
	}
}

// WithIdentity returns a context as the auth interceptor would have built it (for tests of handlers that read the caller).
func WithIdentity(ctx context.Context, userID, role string, mfa bool) context.Context {
	ctx = context.WithValue(ctx, userIDContextKey, userID)
	ctx = context.WithValue(ctx, roleContextKey, role)
	return context.WithValue(ctx, mfaContextKey, mfa)
}
