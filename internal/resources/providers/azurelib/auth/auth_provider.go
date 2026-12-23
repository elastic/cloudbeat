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
	"fmt"
	"os"

	"github.com/Azure/azure-sdk-for-go/sdk/azidentity"
	"github.com/elastic/beats/v7/x-pack/libbeat/common/identityfederation"

	"github.com/elastic/cloudbeat/internal/config"
	"github.com/elastic/cloudbeat/internal/infra/clog"
)

type AzureAuthProvider struct{}

type AzureAuthProviderAPI interface {
	FindDefaultCredentials(options *azidentity.DefaultAzureCredentialOptions) (*azidentity.DefaultAzureCredential, error)
	FindClientSecretCredentials(tenantID string, clientID string, clientSecret string, options *azidentity.ClientSecretCredentialOptions) (*azidentity.ClientSecretCredential, error)
	FindCertificateCredential(tenantID string, clientID string, certPath string, password string, options *azidentity.ClientCertificateCredentialOptions) (*azidentity.ClientCertificateCredential, error)
	FindClientAssertionCredentials(tenantID string, clientID string, options *azidentity.ClientAssertionCredentialOptions) (*azidentity.ClientAssertionCredential, error)
}

// FindDefaultCredentials is a wrapper around azidentity.NewDefaultAzureCredential to make it easier to mock
func (a *AzureAuthProvider) FindDefaultCredentials(options *azidentity.DefaultAzureCredentialOptions) (*azidentity.DefaultAzureCredential, error) {
	return azidentity.NewDefaultAzureCredential(options)
}

// FindClientSecretCredentials is a wrapper around azidentity.NewClientSecretCredential to make it easier to mock
func (a *AzureAuthProvider) FindClientSecretCredentials(tenantID string, clientID string, clientSecret string, options *azidentity.ClientSecretCredentialOptions) (*azidentity.ClientSecretCredential, error) {
	return azidentity.NewClientSecretCredential(tenantID, clientID, clientSecret, options)
}

// FindCertificateCredential is a wrapper around azidentity.NewClientCertificateCredential and azidentity.ParseCertificates that loads certificates and a private key, in PEM or PKCS12 format.
func (a *AzureAuthProvider) FindCertificateCredential(tenantID string, clientID string, certPath string, password string, options *azidentity.ClientCertificateCredentialOptions) (*azidentity.ClientCertificateCredential, error) {
	certData, err := os.ReadFile(certPath)
	if err != nil {
		return nil, fmt.Errorf("error trying to read certificate file %s: %s", certPath, err.Error())
	}

	// ParseCertificates requires nil password if the private key isn't encrypted. It can't decrypt keys in PEM format.
	var pwd []byte
	if len(password) > 0 {
		pwd = []byte(password)
	}
	certs, key, err := azidentity.ParseCertificates(certData, pwd)
	if err != nil {
		return nil, fmt.Errorf("error trying to load certificate from %s: %s", certPath, err.Error())
	}

	return azidentity.NewClientCertificateCredential(tenantID, clientID, certs, key, options)
}

// wiiEntraAudience is the audience Microsoft Entra requires in the token of a federated identity credential.
const wiiEntraAudience = "api://AzureADTokenExchange"

// FindClientAssertionCredentials creates an Azure credential that authenticates with a JWT as the client assertion.
// The agentless controller selects the source of the JWT through the environment:
//   - Workload Identity (WORKLOAD_IDENTITY_ISSUER_URL): the JWT comes from the Elastic workload identity issuer.
//   - Otherwise it is read from the file at CLOUD_CONNECTORS_ID_TOKEN_FILE, on each token refresh.
//
// Workload Identity is checked first, the same order the AWS flow uses.
func (a *AzureAuthProvider) FindClientAssertionCredentials(tenantID string, clientID string, options *azidentity.ClientAssertionCredentialOptions) (*azidentity.ClientAssertionCredential, error) {
	if issuerURL := os.Getenv(identityfederation.WIIIssuerURLEnvVar); issuerURL != "" {
		return newWIIClientAssertionCredential(issuerURL, tenantID, clientID, options)
	}

	jwtFilePath := os.Getenv(config.CloudConnectorsJWTPathEnvVar)
	if jwtFilePath == "" {
		return nil, fmt.Errorf("environment variable %s is required for client assertion credentials", config.CloudConnectorsJWTPathEnvVar)
	}

	return identityfederation.AzureNewClientAssertionCredential(identityfederation.AzureParams{
		TenantID:    tenantID,
		ClientID:    clientID,
		JWTFilePath: jwtFilePath,
		Options:     options,
	})
}

// newWIIClientAssertionCredential creates an Azure credential whose client assertion is a token from
// the Elastic workload identity issuer. The token is fetched over mTLS with the client certificate the
// agentless controller mounts, and again on each Entra token refresh once it is close to expiry.
// The customer's managed identity trusts the issuer of the organization through a federated identity
// credential, and binds the token subject to one deployment or project.
func newWIIClientAssertionCredential(issuerURL string, tenantID string, clientID string, options *azidentity.ClientAssertionCredentialOptions) (*azidentity.ClientAssertionCredential, error) {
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

	tokenSource, err := identityfederation.NewWIITokenSource(issuerURL, certFile, keyFile, wiiEntraAudience, clog.NewLogger("azure").Logger)
	if err != nil {
		return nil, fmt.Errorf("failed to configure the workload identity token source: %w", err)
	}

	getAssertion := func(_ context.Context) (string, error) {
		token, err := tokenSource.GetIdentityToken()
		if err != nil {
			return "", err
		}
		return string(token), nil
	}

	return azidentity.NewClientAssertionCredential(tenantID, clientID, getAssertion, options)
}
