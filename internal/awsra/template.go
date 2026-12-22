package awsra

import (
	"encoding/json"
	"errors"
)

// Template is a CloudFormation template that lets this Mac's certificate, and
// no other, assume one role. A renewal deploys to the same stack and changes
// only the trust anchor's certificate.
func Template(e *Enrollment) ([]byte, error) {
	if e.CACertificate == "" {
		return nil, errors.New("this enrollment has no CA certificate to deploy")
	}
	fingerprint, err := e.Fingerprint()
	if err != nil {
		return nil, err
	}
	type m = map[string]any
	getAtt := func(resource, attr string) m { return m{"Fn::GetAtt": []string{resource, attr}} }
	return json.MarshalIndent(m{
		"AWSTemplateFormatVersion": "2010-09-09",
		"Description":              "tsm: AWS access for one Mac with Touch ID (IAM Roles Anywhere)",
		"Resources": m{
			"TrustAnchor": m{
				"Type": "AWS::RolesAnywhere::TrustAnchor",
				"Properties": m{
					"Name":    e.CommonName,
					"Enabled": true,
					"Source": m{
						"SourceType": "CERTIFICATE_BUNDLE",
						"SourceData": m{"X509CertificateData": e.CACertificate},
					},
				},
			},
			"Role": m{
				"Type": "AWS::IAM::Role",
				"Properties": m{
					// IAM does not accept a maximum below one hour. The
					// profile below sets the real session length.
					"MaxSessionDuration": max(3600, e.DurationSeconds),
					"ManagedPolicyArns":  []string{e.PolicyARN},
					"AssumeRolePolicyDocument": m{
						"Version": "2012-10-17",
						"Statement": []m{{
							"Effect":    "Allow",
							"Principal": m{"Service": "rolesanywhere.amazonaws.com"},
							"Action":    []string{"sts:AssumeRole", "sts:TagSession", "sts:SetSourceIdentity"},
							"Condition": m{
								"ArnEquals":    m{"aws:SourceArn": getAtt("TrustAnchor", "TrustAnchorArn")},
								"StringEquals": m{"aws:PrincipalTag/x509Subject/CN": e.CommonName},
							},
						}},
					},
				},
			},
			"Profile": m{
				"Type": "AWS::RolesAnywhere::Profile",
				"Properties": m{
					"Name":            e.CommonName,
					"Enabled":         true,
					"DurationSeconds": e.DurationSeconds,
					"RoleArns":        []m{getAtt("Role", "Arn")},
				},
			},
		},
		"Outputs": m{
			"TrustAnchorArn":    m{"Value": getAtt("TrustAnchor", "TrustAnchorArn")},
			"ProfileArn":        m{"Value": getAtt("Profile", "ProfileArn")},
			"RoleArn":           m{"Value": getAtt("Role", "Arn")},
			"CertificateSHA256": m{"Value": fingerprint},
		},
	}, "", "  ")
}
