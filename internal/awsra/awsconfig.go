package awsra

import (
	"errors"
	"fmt"
	"regexp"
	"slices"
	"strings"
)

var (
	sectionPattern = regexp.MustCompile(`^\s*\[\s*([^\]]*?)\s*\]`)
	settingPattern = regexp.MustCompile(`^([A-Za-z0-9_]+)\s*=\s*(.*?)\s*$`)
	profilePattern = regexp.MustCompile(`^[A-Za-z0-9_.-]+$`)
)

// These settings give a profile its credentials. The aws CLI prefers most of
// them to credential_process, so they cannot stay in the same profile.
var credentialSettings = []string{
	"login_session", "sso_session", "sso_start_url", "role_arn", "source_profile", "credential_source",
	"credential_process", "web_identity_token_file", "aws_access_key_id", "aws_secret_access_key", "aws_session_token",
}

type configSection struct {
	name     string // "default" for both [default] and [profile default]
	line     int
	settings map[string]string
}

func parseAWSConfig(text string) []configSection {
	var sections []configSection
	for i, line := range strings.Split(text, "\n") {
		if m := sectionPattern.FindStringSubmatch(line); m != nil {
			name := m[1]
			if fields := strings.Fields(name); len(fields) > 1 && fields[0] == "profile" {
				name = strings.Trim(strings.Join(fields[1:], " "), `"'`)
			}
			sections = append(sections, configSection{name, i, map[string]string{}})
		} else if m := settingPattern.FindStringSubmatch(line); m != nil && len(sections) > 0 {
			sections[len(sections)-1].settings[strings.ToLower(m[1])] = m[2]
		}
	}
	return sections
}

// DescribeDefault returns the settings of the default profile for display, one
// on each line, or "" if there are none. It hides values that are secret.
func DescribeDefault(config string) string {
	sections := parseAWSConfig(config)
	lines := strings.Split(config, "\n")
	var out []string
	for i, s := range sections {
		if s.name != "default" {
			continue
		}
		end := len(lines)
		if i+1 < len(sections) {
			end = sections[i+1].line
		}
		for _, line := range lines[s.line+1 : end] {
			m := settingPattern.FindStringSubmatch(line)
			if m == nil {
				continue
			}
			value := m[2]
			switch strings.ToLower(m[1]) {
			case "aws_access_key_id", "aws_secret_access_key", "aws_session_token":
				value = "(hidden)"
			}
			out = append(out, m[1]+" = "+value)
		}
	}
	return strings.Join(out, "\n")
}

// MakeDefault changes the text of an AWS config file so that the default
// profile uses process. A default profile that has credentials keeps all its
// settings under the name keepAs. moved reports whether that was necessary.
func MakeDefault(config, credentials, process, region, keepAs string) (out string, moved bool, err error) {
	if !profilePattern.MatchString(keepAs) || keepAs == "default" {
		return "", false, fmt.Errorf("invalid profile name %q", keepAs)
	}
	sections := parseAWSConfig(config)
	secrets := parseAWSConfig(credentials)
	var current *configSection
	for i, s := range append(slices.Clone(sections), secrets...) {
		if s.settings["source_profile"] == "default" {
			return "", false, fmt.Errorf("profile '%s' uses the default profile as its source_profile. Change that first", s.name)
		}
		if i >= len(sections) {
			if s.name == "default" {
				return "", false, errors.New("the AWS credentials file has a [default] section, which the aws CLI prefers to tsm. Rename or remove it first")
			}
			continue
		}
		if s.name == "default" {
			if current != nil {
				return "", false, errors.New("the AWS config file has more than one default profile")
			}
			current = &sections[i]
		}
	}

	if current == nil {
		return appendDefault(config, region, "", process), false, nil
	}
	lines := strings.Split(config, "\n")
	if !slices.ContainsFunc(credentialSettings, func(k string) bool { _, ok := current.settings[k]; return ok }) {
		lines = slices.Insert(lines, current.line+1, "credential_process = "+process)
		return strings.Join(lines, "\n"), false, nil
	}
	for _, s := range append(sections, secrets...) {
		if s.name == keepAs {
			return "", false, fmt.Errorf("profile '%s' exists. Select a different name for the current default profile with --keep-as", keepAs)
		}
	}
	lines[current.line] = "[profile " + keepAs + "]"
	if r := current.settings["region"]; r != "" {
		region = r
	}
	return appendDefault(strings.Join(lines, "\n"), region, current.settings["output"], process), true, nil
}

func appendDefault(config, region, output, process string) string {
	var b strings.Builder
	if text := strings.TrimRight(config, "\n"); text != "" {
		b.WriteString(text + "\n\n")
	}
	fmt.Fprintf(&b, "[default]\nregion = %s\n", region)
	if output != "" {
		fmt.Fprintf(&b, "output = %s\n", output)
	}
	fmt.Fprintf(&b, "credential_process = %s\n", process)
	return b.String()
}
