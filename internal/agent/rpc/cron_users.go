package rpc

import (
	"context"
	"fmt"
	"os"
	"os/exec"
	"regexp"
	"strconv"
	"strings"
)

// Multi-user crontab (cron-design.md M4 D21-D22): user param validation and system user enumeration.

// cronUserRe user-name whitelist: POSIX conventional shape, case-sensitive, rejects weird shapes and overlong
// names; does not accept numeric uid forms (the getent name is the stable key). Under argv forwarding the
// injection surface is already zero; the regex is a second gate (same rule on server).
var cronUserRe = regexp.MustCompile(`^[a-z_][a-z0-9_-]{0,31}$`)

// cronLookPath injectable (replaced in tests)
var cronLookPath = exec.LookPath

// osReadFile injectable (tests cover the fallback failure branch when /etc/passwd is unreadable)
var osReadFile = os.ReadFile

// validateCronUser lets empty through (default = current running user), validates non-empty against the whitelist
func validateCronUser(user string) error {
	if user == "" {
		return nil
	}
	if !cronUserRe.MatchString(user) {
		return fmt.Errorf("invalid user name %q", user)
	}
	return nil
}

// cronUserFromParams extracts the optional user param and validates it (M4 D21)
func cronUserFromParams(params map[string]interface{}) (string, error) {
	user := ""
	if params != nil {
		user = strings.TrimSpace(paramString(params, "user"))
	}
	if err := validateCronUser(user); err != nil {
		return "", err
	}
	return user, nil
}

// CronUserEntry system user entry (enumerated for dropdown selection, M4 D22)
type CronUserEntry struct {
	Name  string `json:"name"`
	UID   int    `json:"uid"`
	Shell string `json:"shell,omitempty"`
}

// Users enumerates system users: getent passwd first (NSS-compatible, covers LDAP/SSSD),
// fallback to parsing /etc/passwd when the command is missing or fails (same line format). Returns
// everything without nologin filtering — service users are often nologin yet are exactly crontab owners (D22).
func (p *CronProvider) Users() (interface{}, error) {
	users, err := listCronUsers(p.run)
	if err != nil {
		return nil, err
	}
	return map[string]interface{}{"users": users}, nil
}

// listCronUsers enumeration implementation; falls back to /etc/passwd when getent is unavailable or errors
func listCronUsers(run Commander) ([]CronUserEntry, error) {
	if _, err := cronLookPath("getent"); err == nil {
		ctx, cancel := context.WithTimeout(context.Background(), nginxTestTimeout)
		defer cancel()
		out, _, err := run(ctx, "getent", "passwd")
		if err == nil {
			return parsePasswdLines(string(out)), nil
		}
		// getent failure (e.g. broken NSS backend) is not fatal, falls to the fallback
	}
	data, err := osReadFile("/etc/passwd")
	if err != nil {
		return nil, fmt.Errorf("enumerate users: %w", err)
	}
	return parsePasswdLines(string(data)), nil
}

// parsePasswdLines parses passwd lines: name:x:uid:gid:gecos:home:shell;
// lines with too few fields or a non-numeric uid are skipped (not fatal)
func parsePasswdLines(data string) []CronUserEntry {
	users := []CronUserEntry{}
	for _, line := range strings.Split(data, "\n") {
		line = strings.TrimSpace(line)
		if line == "" {
			continue
		}
		f := strings.Split(line, ":")
		if len(f) < 3 || f[0] == "" {
			continue
		}
		uid, err := strconv.Atoi(f[2])
		if err != nil {
			continue
		}
		entry := CronUserEntry{Name: f[0], UID: uid}
		if len(f) >= 7 {
			entry.Shell = f[6]
		}
		users = append(users, entry)
	}
	return users
}
