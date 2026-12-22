package awsra

import (
	"crypto/sha256"
	"crypto/x509"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"strings"
	"time"
)

// Enrollment is what this Mac needs to start AWS sessions. None of it is
// secret: KeyBlob works only in this Mac's Secure Enclave, after Touch ID.
type Enrollment struct {
	Name            string `json:"name"`
	CommonName      string `json:"common_name"` // also the CloudFormation stack name
	Region          string `json:"region"`
	PolicyARN       string `json:"policy_arn"`
	DurationSeconds int    `json:"duration_seconds"`
	Days            int    `json:"days"`
	KeyBlob         string `json:"key_blob"`
	Certificate     string `json:"certificate"`
	TrustAnchorARN  string `json:"trust_anchor_arn,omitempty"`
	ProfileARN      string `json:"profile_arn,omitempty"`
	RoleARN         string `json:"role_arn,omitempty"`
}

// RenewWarning is how long before the certificate expires tsm starts to say so.
const RenewWarning = 30 * 24 * time.Hour

var (
	namePattern   = regexp.MustCompile(`^[a-z0-9]([a-z0-9-]{0,30}[a-z0-9])?$`)
	regionPattern = regexp.MustCompile(`^[a-z]{2}(-[a-z]+)+-[0-9]+$`)
	policyPattern = regexp.MustCompile(`^arn:aws:iam::(aws|[0-9]{12}):policy/[A-Za-z0-9_+=,.@/-]+$`)
	anchorPattern = regexp.MustCompile(`^arn:aws:rolesanywhere:([a-z0-9-]+):([0-9]{12}):trust-anchor/[0-9a-f-]+$`)
	raProfPattern = regexp.MustCompile(`^arn:aws:rolesanywhere:([a-z0-9-]+):([0-9]{12}):profile/[0-9a-f-]+$`)
	rolePattern   = regexp.MustCompile(`^arn:aws:iam::([0-9]{12}):role/[A-Za-z0-9_+=,.@/-]+$`)
)

func ValidateName(name string) error {
	if !namePattern.MatchString(name) {
		return fmt.Errorf("invalid name %q: use 1-32 lowercase letters, digits, and hyphens", name)
	}
	return nil
}

// Validate checks the settings that the user chooses.
func (e *Enrollment) Validate() error {
	if err := ValidateName(e.Name); err != nil {
		return err
	}
	if !regionPattern.MatchString(e.Region) || strings.HasPrefix(e.Region, "cn-") ||
		strings.HasPrefix(e.Region, "us-gov-") || strings.HasPrefix(e.Region, "us-iso") {
		return fmt.Errorf("invalid region %q: use a commercial AWS region, for example us-west-2", e.Region)
	}
	if !policyPattern.MatchString(e.PolicyARN) {
		return fmt.Errorf("invalid policy %q: use an AWS managed policy name or a policy ARN", e.PolicyARN)
	}
	if e.DurationSeconds < 900 || e.DurationSeconds > 43200 {
		return errors.New("session duration must be from 15m to 12h")
	}
	if e.Days < 1 || e.Days > 3650 {
		return errors.New("certificate lifetime must be from 1 to 3650 days")
	}
	return nil
}

// PolicyARN expands the name of an AWS managed policy. An ARN is unchanged.
func PolicyARN(policy string) string {
	if policy == "" || strings.HasPrefix(policy, "arn:") {
		return policy
	}
	return "arn:aws:iam::aws:policy/" + policy
}

func (e *Enrollment) cert() (*x509.Certificate, error) {
	cert, err := parsePEM(e.Certificate)
	if err != nil {
		return nil, fmt.Errorf("read certificate of AWS enrollment '%s': %w", e.Name, err)
	}
	return cert, nil
}

// Expires is when the certificate stops working.
func (e *Enrollment) Expires() (time.Time, error) {
	cert, err := e.cert()
	if err != nil {
		return time.Time{}, err
	}
	return cert.NotAfter, nil
}

// Fingerprint identifies the certificate. The stack returns it as an output,
// so Link can tell that the stack trusts this certificate, not an older one.
func (e *Enrollment) Fingerprint() (string, error) {
	cert, err := e.cert()
	if err != nil {
		return "", err
	}
	sum := sha256.Sum256(cert.Raw)
	return hex.EncodeToString(sum[:]), nil
}

// ID names this exact enrollment to the daemon. A renewal changes it, so
// sessions from the old certificate are not reused.
func (e *Enrollment) ID() string {
	sum := sha256.Sum256([]byte(strings.Join([]string{
		e.TrustAnchorARN, e.ProfileARN, e.RoleARN, e.Region, fmt.Sprint(e.DurationSeconds), e.Certificate,
	}, "\n")))
	return hex.EncodeToString(sum[:])
}

// Link adds the ARNs from the CloudFormation stack's outputs, given as the
// JSON array that `aws cloudformation describe-stacks` returns.
func (e *Enrollment) Link(outputs []byte) error {
	var list []struct{ OutputKey, OutputValue string }
	if err := json.Unmarshal(outputs, &list); err != nil {
		return fmt.Errorf("stack outputs are not the expected JSON array: %w", err)
	}
	got := map[string]string{}
	for _, o := range list {
		got[o.OutputKey] = o.OutputValue
	}
	want, err := e.Fingerprint()
	if err != nil {
		return err
	}
	if got["CertificateSHA256"] != want {
		return errors.New("the stack does not have the newest certificate. Deploy the template from 'tsm aws enroll' first")
	}
	a := anchorPattern.FindStringSubmatch(got["TrustAnchorArn"])
	p := raProfPattern.FindStringSubmatch(got["ProfileArn"])
	r := rolePattern.FindStringSubmatch(got["RoleArn"])
	if a == nil || p == nil || r == nil {
		return errors.New("the stack outputs do not have valid TrustAnchorArn, ProfileArn, and RoleArn values")
	}
	if a[1] != e.Region || p[1] != e.Region || a[2] != p[2] || a[2] != r[1] {
		return errors.New("the stack outputs do not agree on the region and account")
	}
	e.TrustAnchorARN, e.ProfileARN, e.RoleARN = a[0], p[0], r[0]
	return nil
}

// Store keeps enrollments as files in one directory.
type Store struct{ Dir string }

func (s Store) path(name, suffix string) string { return filepath.Join(s.Dir, name+suffix) }

// TemplatePath is where enroll writes the CloudFormation template.
func (s Store) TemplatePath(name string) string { return s.path(name, ".template.json") }

// LockPath is the file that serializes session requests.
func (s Store) LockPath(name string) string { return s.path(name, ".lock") }

// Load returns the linked enrollment, or an fs.ErrNotExist error.
func (s Store) Load(name string) (*Enrollment, error) { return s.read(name, ".json") }

// LoadPending returns the enrollment that waits for Link.
func (s Store) LoadPending(name string) (*Enrollment, error) { return s.read(name, ".pending.json") }

func (s Store) read(name, suffix string) (*Enrollment, error) {
	if err := ValidateName(name); err != nil {
		return nil, err
	}
	data, err := os.ReadFile(s.path(name, suffix))
	if err != nil {
		return nil, err
	}
	var e Enrollment
	if err := json.Unmarshal(data, &e); err != nil {
		return nil, fmt.Errorf("read AWS enrollment '%s': %w", name, err)
	}
	return &e, nil
}

// SavePending stores a new enrollment next to the one in use, with its
// template. The one in use continues to work until Promote.
func (s Store) SavePending(e *Enrollment, template []byte) error {
	if err := s.write(s.TemplatePath(e.Name), template); err != nil {
		return err
	}
	data, err := json.MarshalIndent(e, "", "  ")
	if err != nil {
		return err
	}
	return s.write(s.path(e.Name, ".pending.json"), data)
}

// Promote replaces the enrollment in use with a linked one.
func (s Store) Promote(e *Enrollment) error {
	data, err := json.MarshalIndent(e, "", "  ")
	if err != nil {
		return err
	}
	if err := s.write(s.path(e.Name, ".json"), data); err != nil {
		return err
	}
	return s.removeAll(e.Name, ".pending.json", ".template.json")
}

// Remove deletes everything this Mac has for an enrollment.
func (s Store) Remove(name string) error {
	return s.removeAll(name, ".json", ".pending.json", ".template.json", ".lock")
}

func (s Store) removeAll(name string, suffixes ...string) error {
	for _, suffix := range suffixes {
		if err := os.Remove(s.path(name, suffix)); err != nil && !errors.Is(err, fs.ErrNotExist) {
			return err
		}
	}
	return nil
}

// List returns the linked enrollments, by name.
func (s Store) List() ([]*Enrollment, error) {
	files, err := filepath.Glob(filepath.Join(s.Dir, "*.json"))
	if err != nil {
		return nil, err
	}
	sort.Strings(files)
	var out []*Enrollment
	for _, f := range files {
		name := strings.TrimSuffix(filepath.Base(f), ".json")
		if ValidateName(name) != nil { // a pending or template file
			continue
		}
		e, err := s.Load(name)
		if err != nil {
			return nil, err
		}
		out = append(out, e)
	}
	return out, nil
}

func (s Store) write(path string, data []byte) error {
	if err := os.MkdirAll(s.Dir, 0o700); err != nil {
		return err
	}
	tmp, err := os.CreateTemp(s.Dir, ".tmp-*") // mode 0600
	if err != nil {
		return err
	}
	defer os.Remove(tmp.Name())
	if _, err := tmp.Write(append(data, '\n')); err != nil {
		tmp.Close()
		return err
	}
	if err := tmp.Close(); err != nil {
		return err
	}
	return os.Rename(tmp.Name(), path)
}
