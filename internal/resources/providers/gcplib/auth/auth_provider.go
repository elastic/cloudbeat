// Licensed to Elasticsearch B.V. under one or more contributor
// license agreements. See the NOTICE file distributed with
// this work for additional information regarding copyright
// ownership. Elasticsearch B.V. licenses this file to you under
// the Apache License, Version 2.0 (the "License"); you may
// not use this file except in compliance with the License.
// You may obtain a copy of the License at
//
//     http://www.apache.org/licenses/LICENSE-2.0
//
// Unless required by applicable law or agreed to in writing,
// software distributed under the License is distributed on an
// "AS IS" BASIS, WITHOUT WARRANTIES OR CONDITIONS OF ANY
// KIND, either express or implied.  See the License for the
// specific language governing permissions and limitations
// under the License.

package auth

import (
	"context"
	"errors"
	"fmt"
	"os"

	"github.com/elastic/beats/v7/x-pack/libbeat/common/identityfederation"
	"golang.org/x/oauth2/google"
	"golang.org/x/oauth2/google/externalaccount"
	"google.golang.org/api/option"

	"github.com/elastic/cloudbeat/internal/config"
	"github.com/elastic/cloudbeat/internal/infra/clog"
)

const (
	wiiGCPTokenURL         = "https://sts.googleapis.com/v1/token"                                  //nolint:gosec // not a credential, it's a public API endpoint
	wiiGCPImpersonationURL = "https://iamcredentials.googleapis.com/v1/projects/-/serviceAccounts/" //nolint:gosec // not a credential, it's a public API endpoint
	wiiGCPSubjectTokenType = "urn:ietf:params:oauth:token-type:jwt"                                 //nolint:gosec // not a credential, it's an IETF token type identifier
	wiiGCPScope            = "https://www.googleapis.com/auth/cloud-platform"
)

// GCPIdentityFederationParams holds GCP-specific parameters for the Identity Federation auth flow.
type GCPIdentityFederationParams struct {
	Audience             string // Workload Identity Federation audience URL
	ServiceAccountEmail  string // Target service account to impersonate
	IdentityFederationID string // Deployment connector ID (Terraform output cloud_connector_id); session name = ResourceID-IdentityFederationID
}

type GoogleAuthProvider struct{}

// FindDefaultCredentials is a wrapper around google.FindDefaultCredentials to make it easier to mock
func (p *GoogleAuthProvider) FindDefaultCredentials(ctx context.Context) (*google.Credentials, error) {
	return google.FindDefaultCredentials(ctx)
}

// FindIdentityFederationCredentials creates GCP client options using Workload Identity Federation
// with direct service account impersonation.
// The agentless controller selects the authentication flow through the environment:
//   - Workload Identity (WORKLOAD_IDENTITY_ISSUER_URL): a token from the Elastic workload identity
//     issuer is exchanged with GCP directly. See findWIICredentials.
//   - Otherwise the exchange goes through the Elastic AWS role:
//     1. Reads JWT from file (ccConfig.JWTFilePath)
//     2. Assumes Elastic's AWS role using AssumeRoleWithWebIdentity
//     3. Uses AWS credentials for GCP Workload Identity Federation token exchange
//     4. Impersonates the target service account in the customer's GCP project
//
// Workload Identity is checked first, the same order the AWS and Azure flows use.
func (p *GoogleAuthProvider) FindIdentityFederationCredentials(ctx context.Context, ccConfig config.CloudConnectorsConfig, params GCPIdentityFederationParams) ([]option.ClientOption, error) {
	if issuerURL := os.Getenv(identityfederation.WIIIssuerURLEnvVar); issuerURL != "" {
		return findWIICredentials(ctx, issuerURL, params)
	}

	if ccConfig.JWTFilePath == "" {
		return nil, errors.New("identity federation config JWTFilePath is required")
	}
	if ccConfig.GlobalRoleARN == "" {
		return nil, errors.New("identity federation config GlobalRoleARN is required")
	}
	if ccConfig.ResourceID == "" {
		return nil, errors.New("identity federation config ResourceID is required")
	}
	if params.IdentityFederationID == "" {
		return nil, errors.New("identity federation config IdentityFederationID is required")
	}

	// Session name must match GCP Workload Identity Federation: elastic_resource_id-identity_federation_id
	sessionName := ccConfig.ResourceID + "-" + params.IdentityFederationID

	tokenSource, err := identityfederation.GCPNewTokenSource(ctx, identityfederation.GCPParams{
		Audience:            params.Audience,
		GlobalRoleARN:       ccConfig.GlobalRoleARN,
		JWTFilePath:         ccConfig.JWTFilePath,
		SessionName:         sessionName,
		ServiceAccountEmail: params.ServiceAccountEmail,
	})
	if err != nil {
		return nil, fmt.Errorf("failed to create external account token source: %w", err)
	}

	return []option.ClientOption{option.WithTokenSource(tokenSource)}, nil
}

// findWIICredentials creates GCP client options that exchange a token from the Elastic workload
// identity issuer with GCP directly. There is no Elastic AWS role and no identity federation ID in
// this flow: an OIDC provider in the customer's workload identity pool trusts the issuer of the
// organization and binds the token subject to one deployment or project.
//
// The authentication flow:
// 1. Gets a JWT from the issuer over mTLS, with the client certificate the agentless controller mounts
// 2. Exchanges the JWT at GCP STS for a federated access token
// 3. Impersonates the target service account in the customer's GCP project
//
// params.Audience is the resource name of the pool provider. It is both the audience of the token
// exchange and the audience of the JWT.
func findWIICredentials(ctx context.Context, issuerURL string, params GCPIdentityFederationParams) ([]option.ClientOption, error) {
	certFile := os.Getenv(identityfederation.WIISSLCertFileEnvVar)
	keyFile := os.Getenv(identityfederation.WIISSLKeyFileEnvVar)
	if certFile == "" || keyFile == "" {
		return nil, fmt.Errorf(
			"%s and %s must be set when %s is configured",
			identityfederation.WIISSLCertFileEnvVar,
			identityfederation.WIISSLKeyFileEnvVar,
			identityfederation.WIIIssuerURLEnvVar,
		)
	}
	if params.Audience == "" {
		return nil, errors.New("identity federation config Audience is required")
	}

	wiiTokenSource, err := identityfederation.NewWIITokenSource(issuerURL, certFile, keyFile, params.Audience, clog.NewLogger("gcp").Logger)
	if err != nil {
		return nil, fmt.Errorf("failed to configure the workload identity token source: %w", err)
	}

	extCfg := externalaccount.Config{
		Audience:             params.Audience,
		SubjectTokenType:     wiiGCPSubjectTokenType,
		TokenURL:             wiiGCPTokenURL,
		Scopes:               []string{wiiGCPScope},
		SubjectTokenSupplier: wiiSubjectTokenSupplier{tokenSource: wiiTokenSource},
	}
	if params.ServiceAccountEmail != "" {
		extCfg.ServiceAccountImpersonationURL = wiiGCPImpersonationURL + params.ServiceAccountEmail + ":generateAccessToken"
	}

	tokenSource, err := externalaccount.NewTokenSource(ctx, extCfg)
	if err != nil {
		return nil, fmt.Errorf("failed to create external account token source: %w", err)
	}

	return []option.ClientOption{option.WithTokenSource(tokenSource)}, nil
}

// wiiSubjectTokenSupplier gives the external account token source the JWT of the workload identity issuer.
// The external account token source does not cache the JWT; the WIITokenSource does.
type wiiSubjectTokenSupplier struct {
	tokenSource *identityfederation.WIITokenSource
}

func (s wiiSubjectTokenSupplier) SubjectToken(_ context.Context, _ externalaccount.SupplierOptions) (string, error) {
	token, err := s.tokenSource.GetIdentityToken()
	if err != nil {
		return "", fmt.Errorf("failed to get the workload identity token: %w", err)
	}
	return string(token), nil
}
