package daemon

import "testing"

func TestCollectAndFilterClientToolEnv(t *testing.T) {
	t.Setenv("PATH", "/custom/bin:/usr/bin")
	t.Setenv("VIRTUAL_ENV", "/proj/.venv")
	t.Setenv("CONDA_PREFIX", "/opt/conda/envs/dev")
	t.Setenv("UNRELATED_SECRET", "do-not-forward")

	collected := CollectClientToolEnv()
	if collected["PATH"] != "/custom/bin:/usr/bin" {
		t.Fatalf("expected PATH forwarded, got %q", collected["PATH"])
	}
	if collected["VIRTUAL_ENV"] != "/proj/.venv" {
		t.Fatalf("expected VIRTUAL_ENV forwarded, got %q", collected["VIRTUAL_ENV"])
	}
	if collected["CONDA_PREFIX"] != "/opt/conda/envs/dev" {
		t.Fatalf("expected CONDA_PREFIX forwarded, got %q", collected["CONDA_PREFIX"])
	}
	if _, leaked := collected["UNRELATED_SECRET"]; leaked {
		t.Fatal("unexpected non-allowlisted variable in CollectClientToolEnv")
	}

	filtered := FilterToolEnv(map[string]string{
		"PATH":     "/a:/b",
		"SECRET":   "nope",
		"NVM_DIR":  "/home/u/.nvm",
		"EMPTYVAR": "",
	})
	if len(filtered) != 2 || filtered["PATH"] != "/a:/b" || filtered["NVM_DIR"] != "/home/u/.nvm" {
		t.Fatalf("unexpected FilterToolEnv result: %#v", filtered)
	}
}
