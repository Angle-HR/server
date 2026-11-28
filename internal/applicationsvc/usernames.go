package applicationsvc

import (
	"fmt"
	"os"
	"strings"
	"time"

	identityv1 "github.com/Angle-HR/server/gen/openhr/identity/v1"
	"github.com/Angle-HR/server/internal/hiring/applications"
	"github.com/Angle-HR/server/internal/hiring/orgclient"
	"github.com/Angle-HR/server/pkg/rpc"
)

const (
	// EnvIdentityUsers is "grpc" to read people's names from the identity service; unset or "db" leaves
	// the timeline without names.
	EnvIdentityUsers = "IDENTITY_USERS"
	// EnvIdentityAddr is the identity service's gRPC address.
	EnvIdentityAddr = "IDENTITY_GRPC_ADDR"
)

// UserNamesFromEnv builds the name lookup the timeline and notes use. With IDENTITY_USERS=grpc it asks the
// identity service (the same setting the hiring service uses for its managers' names); otherwise it returns
// nil, and the timeline shows no names.
func UserNamesFromEnv() (applications.UserNames, func(), error) {
	switch v := strings.ToLower(strings.TrimSpace(os.Getenv(EnvIdentityUsers))); v {
	case "", "db":
		return nil, func() {}, nil
	case "grpc":
	default:
		return nil, nil, fmt.Errorf("%s=%q: want db or grpc", EnvIdentityUsers, v)
	}
	addr := strings.TrimSpace(os.Getenv(EnvIdentityAddr))
	if addr == "" {
		return nil, nil, fmt.Errorf("%s=grpc requires %s", EnvIdentityUsers, EnvIdentityAddr)
	}
	timeout := defaultOrgTimeout
	if d, err := time.ParseDuration(strings.TrimSpace(os.Getenv(EnvOrgTimeout))); err == nil && d > 0 {
		timeout = d
	}
	conn, err := rpc.Dial(addr, "identity", rpc.Options{DefaultTimeout: timeout})
	if err != nil {
		return nil, nil, fmt.Errorf("applicationsvc: dial identity %s: %w", addr, err)
	}
	return &orgclient.GRPCUsers{Client: identityv1.NewIdentityServiceClient(conn), Timeout: timeout},
		func() { _ = conn.Close() }, nil
}
