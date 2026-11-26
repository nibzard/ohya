package main

import (
	"io"
	"slices"
	"testing"
)

func TestParseInstallArgsFlagsAndTerminator(t *testing.T) {
	cases := []struct {
		name      string
		args      []string
		wantDir   string
		wantVer   string
		wantDry   bool
		wantSetup []string
	}{
		{
			name:      "single dash dry-run",
			args:      []string{"-dry-run", "--no-service"},
			wantDir:   "/default/bin",
			wantDry:   true,
			wantSetup: []string{"-dry-run", "--no-service"},
		},
		{
			name:      "double dash dry-run",
			args:      []string{"--dry-run", "--no-agents"},
			wantDir:   "/default/bin",
			wantDry:   true,
			wantSetup: []string{"--dry-run", "--no-agents"},
		},
		{
			name:      "single dash dry-run true",
			args:      []string{"-dry-run=true"},
			wantDir:   "/default/bin",
			wantDry:   true,
			wantSetup: []string{"-dry-run=true"},
		},
		{
			name:      "single dash dry-run 1",
			args:      []string{"-dry-run=1"},
			wantDir:   "/default/bin",
			wantDry:   true,
			wantSetup: []string{"-dry-run=1"},
		},
		{
			name:      "single dash dry-run false after true",
			args:      []string{"--dry-run", "-dry-run=false"},
			wantDir:   "/default/bin",
			wantDry:   false,
			wantSetup: []string{"--dry-run", "-dry-run=false"},
		},
		{
			name:      "double dash dry-run 0",
			args:      []string{"-dry-run", "--dry-run=0"},
			wantDir:   "/default/bin",
			wantDry:   false,
			wantSetup: []string{"-dry-run", "--dry-run=0"},
		},
		{
			name:      "single dash bin-dir and version",
			args:      []string{"-bin-dir", "/opt/bin", "-version", "v1.2.3", "-dry-run"},
			wantDir:   "/opt/bin",
			wantVer:   "v1.2.3",
			wantDry:   true,
			wantSetup: []string{"-dry-run"},
		},
		{
			name:      "single dash equals bin-dir and version",
			args:      []string{"-bin-dir=/opt/bin", "-version=v2.0.0"},
			wantDir:   "/opt/bin",
			wantVer:   "v2.0.0",
			wantDry:   false,
			wantSetup: nil,
		},
		{
			name:      "terminator stops install flag parsing",
			args:      []string{"-bin-dir", "/opt/bin", "--", "-dry-run", "--dry-run", "-version", "v9.9.9"},
			wantDir:   "/opt/bin",
			wantVer:   "",
			wantDry:   false,
			wantSetup: []string{"--", "-dry-run", "--dry-run", "-version", "v9.9.9"},
		},
		{
			name:      "triple dash ignored as install dry-run",
			args:      []string{"---dry-run"},
			wantDir:   "/default/bin",
			wantDry:   false,
			wantSetup: []string{"---dry-run"},
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			dir, ver, dry, setupArgs, err := parseInstallArgs(tc.args, "/default/bin")
			if err != nil {
				t.Fatalf("unexpected error: %v", err)
			}
			if dir != tc.wantDir || ver != tc.wantVer || dry != tc.wantDry {
				t.Fatalf("got (%q, %q, %v), want (%q, %q, %v)", dir, ver, dry, tc.wantDir, tc.wantVer, tc.wantDry)
			}
			if !slices.Equal(setupArgs, tc.wantSetup) {
				t.Fatalf("setupArgs = %v, want %v", setupArgs, tc.wantSetup)
			}
		})
	}
}

func TestParseInstallArgsErrors(t *testing.T) {
	for _, args := range [][]string{
		{"-bin-dir"},
		{"--bin-dir"},
		{"-version"},
		{"--version"},
		{"-dry-run=invalid"},
		{"--dry-run=yes"},
	} {
		if _, _, _, _, err := parseInstallArgs(args, "/default/bin"); err == nil {
			t.Fatalf("parseInstallArgs(%v) succeeded; want usage error", args)
		}
	}
}

func TestParseInstallArgsAgreesWithSetupFlagParsing(t *testing.T) {
	for _, args := range [][]string{
		{"-dry-run"},
		{"--dry-run"},
		{"-dry-run=true"},
		{"-dry-run=false"},
		{"--dry-run=1"},
		{"--dry-run=0"},
		{"--dry-run", "-dry-run=false"},
		{"-bin-dir", "/tmp/bin", "--"},
	} {
		_, _, installDry, setupArgs, err := parseInstallArgs(args, "/default/bin")
		if err != nil {
			t.Fatalf("parseInstallArgs(%v) = %v", args, err)
		}
		c := newCommandFlags(setupSpec)
		setupDry := c.fs.Bool("dry-run", false, "")
		if err := c.parse(setupArgs, io.Discard); err != nil {
			t.Fatalf("setup parse(%v) = %v", setupArgs, err)
		}
		if installDry != *setupDry {
			t.Fatalf("args %v: installDry=%v differs from setupDry=%v", args, installDry, *setupDry)
		}
	}
}
