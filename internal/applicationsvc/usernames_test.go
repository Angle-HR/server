package applicationsvc

import "testing"

func TestUserNamesFromEnv(t *testing.T) {
	for _, mode := range []string{"", "db"} {
		t.Setenv(EnvIdentityUsers, mode)
		names, closeFn, err := UserNamesFromEnv()
		if err != nil || names != nil {
			t.Fatalf("mode %q: names=%v err=%v, want none", mode, names, err)
		}
		closeFn()
	}

	t.Setenv(EnvIdentityUsers, "grpc")
	t.Setenv(EnvIdentityAddr, "")
	if _, _, err := UserNamesFromEnv(); err == nil {
		t.Fatal("grpc without an address was accepted")
	}

	t.Setenv(EnvIdentityUsers, "nonsense")
	if _, _, err := UserNamesFromEnv(); err == nil {
		t.Fatal("an unknown mode was accepted")
	}
}
