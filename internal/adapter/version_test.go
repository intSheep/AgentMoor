package adapter

import (
	"context"
	"os"
	"path/filepath"
	"testing"
)

type versionFixture struct{}

func (versionFixture) Descriptor() Descriptor {
	return Descriptor{ID: "version-fixture", Version: "1", TestedRuntime: "1.2.3"}
}
func (versionFixture) Detect(context.Context, *os.Root) ([]string, error) { return nil, nil }

type normalizedVersionFixture struct{ versionFixture }

func (normalizedVersionFixture) NormalizeRuntimeVersion(raw string) (string, bool) {
	if raw == "Fixture CLI 1.2.3.\nRun the updater explicitly." {
		return "1.2.3", true
	}
	return raw, false
}

func TestInspectUsesOptionalAdapterVersionNormalization(t *testing.T) {
	for _, tc := range []struct {
		name            string
		adapter         Adapter
		output, version string
		tested          bool
	}{
		{"existing-one-line", versionFixture{}, "1.2.3\n", "1.2.3", true},
		{"unregistered-shape", versionFixture{}, "Fixture CLI 1.2.3.\nRun the updater explicitly.\n", "Fixture CLI 1.2.3.\nRun the updater explicitly.", false},
		{"known-native-shape", normalizedVersionFixture{}, "Fixture CLI 1.2.3.\nRun the updater explicitly.\n", "1.2.3", true},
		{"canonical-without-native-shape", normalizedVersionFixture{}, "1.2.3\n", "1.2.3", false},
		{"different-version", normalizedVersionFixture{}, "Fixture CLI 1.2.4.\nRun the updater explicitly.\n", "Fixture CLI 1.2.4.\nRun the updater explicitly.", false},
		{"truncated", normalizedVersionFixture{}, "Fixture CLI 1.2.3.\n", "Fixture CLI 1.2.3.", false},
		{"extra-line", normalizedVersionFixture{}, "Fixture CLI 1.2.3.\nRun the updater explicitly.\nUnverified extra output", "Fixture CLI 1.2.3.\nRun the updater explicitly.\nUnverified extra output", false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			workspace := t.TempDir()
			root, err := os.OpenRoot(workspace)
			if err != nil {
				t.Fatal(err)
			}
			defer root.Close()
			exe := filepath.Join(t.TempDir(), "native-version")
			if err := os.WriteFile(exe+".stdout", []byte(tc.output), 0600); err != nil {
				t.Fatal(err)
			}
			if err := os.WriteFile(exe, []byte("#!/bin/sh\ntest \"$1\" = --version || exit 97\nexec /bin/cat \"$0.stdout\"\n"), 0700); err != nil {
				t.Fatal(err)
			}
			info, err := Inspect(t.Context(), tc.adapter, root, exe)
			if err != nil || info.RuntimeVersion != tc.version || info.Tested != tc.tested {
				t.Fatal("version identity or unknown-output refusal changed", info, err)
			}
		})
	}
}
