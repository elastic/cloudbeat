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

package evaluator

import (
	"context"
	"io/fs"
	"path/filepath"
	"strings"
	"testing"

	"github.com/open-policy-agent/opa/v1/rego"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// excludeTestFiles skips the test.rego files, so only the policy code is loaded.
func excludeTestFiles(abspath string, _ fs.FileInfo, _ int) bool {
	return strings.HasSuffix(abspath, "test.rego")
}

func prepareFindingQuery(t *testing.T, bundleDir, rule string) rego.PreparedEvalQuery {
	t.Helper()
	query, err := rego.New(
		rego.Query("data.compliance.cis_k8s.rules."+rule+".finding"),
		rego.Load([]string{bundleDir}, excludeTestFiles),
	).PrepareForEval(context.Background())
	require.NoError(t, err)
	return query
}

// TestKubeServiceAccountsEvidence checks that the CIS K8s 5.1.5 and 5.1.6 findings carry the
// evaluated Pod and ServiceAccount values in their evidence, for both passing and failing results.
// Unset fields are reported as null.
func TestKubeServiceAccountsEvidence(t *testing.T) {
	bundleDir, err := filepath.Abs("../../security-policies/bundle")
	require.NoError(t, err)

	queries := map[string]rego.PreparedEvalQuery{
		"cis_5_1_5": prepareFindingQuery(t, bundleDir, "cis_5_1_5"),
		"cis_5_1_6": prepareFindingQuery(t, bundleDir, "cis_5_1_6"),
	}

	podInput := func(spec map[string]any) map[string]any {
		return map[string]any{
			"type": "k8s_object",
			"resource": map[string]any{
				"kind":     "Pod",
				"metadata": map[string]any{"name": "pod"},
				"spec":     spec,
			},
		}
	}
	saInput := func(name string, automount any) map[string]any {
		resource := map[string]any{
			"kind":     "ServiceAccount",
			"metadata": map[string]any{"name": name},
		}
		if automount != nil {
			resource["automountServiceAccountToken"] = automount
		}
		return map[string]any{"type": "k8s_object", "resource": resource}
	}

	tests := []struct {
		name       string
		rule       string
		input      map[string]any
		evaluation string
		key        string
		expected   []any
	}{
		{
			name:       "5.1.6 pod with automount true fails",
			rule:       "cis_5_1_6",
			input:      podInput(map[string]any{"serviceAccount": "app-sa", "serviceAccountName": "app-sa", "automountServiceAccountToken": true}),
			evaluation: "failed",
			key:        "serviceAccounts",
			expected: []any{map[string]any{
				"serviceAccountName":           "app-sa",
				"automountServiceAccountToken": true,
			}},
		},
		{
			name:       "5.1.6 pod with automount unset passes with null",
			rule:       "cis_5_1_6",
			input:      podInput(map[string]any{"serviceAccountName": "app-sa"}),
			evaluation: "passed",
			key:        "serviceAccounts",
			expected: []any{map[string]any{
				"serviceAccountName":           "app-sa",
				"automountServiceAccountToken": nil,
			}},
		},
		{
			name:       "5.1.6 service account with automount true fails",
			rule:       "cis_5_1_6",
			input:      saInput("default", true),
			evaluation: "failed",
			key:        "serviceAccount",
			expected: []any{map[string]any{
				"name":                         "default",
				"automountServiceAccountToken": true,
			}},
		},
		{
			name:       "5.1.6 service account with automount unset passes with null",
			rule:       "cis_5_1_6",
			input:      saInput("sa", nil),
			evaluation: "passed",
			key:        "serviceAccount",
			expected: []any{map[string]any{
				"name":                         "sa",
				"automountServiceAccountToken": nil,
			}},
		},
		{
			name:       "5.1.5 pod with only deprecated serviceAccount default fails",
			rule:       "cis_5_1_5",
			input:      podInput(map[string]any{"serviceAccount": "default"}),
			evaluation: "failed",
			key:        "serviceAccounts",
			expected: []any{map[string]any{
				"serviceAccountName":           "default",
				"automountServiceAccountToken": nil,
			}},
		},
		{
			name:       "5.1.5 pod with its own serviceAccountName passes",
			rule:       "cis_5_1_5",
			input:      podInput(map[string]any{"serviceAccount": "app-sa", "serviceAccountName": "app-sa"}),
			evaluation: "passed",
			key:        "serviceAccounts",
			expected: []any{map[string]any{
				"serviceAccountName":           "app-sa",
				"automountServiceAccountToken": nil,
			}},
		},
		{
			name:       "5.1.5 default service account with automount true fails",
			rule:       "cis_5_1_5",
			input:      saInput("default", true),
			evaluation: "failed",
			key:        "serviceAccount",
			expected: []any{map[string]any{
				"name":                         "default",
				"automountServiceAccountToken": true,
			}},
		},
		{
			name:       "5.1.5 default service account with automount false passes",
			rule:       "cis_5_1_5",
			input:      saInput("default", false),
			evaluation: "passed",
			key:        "serviceAccount",
			expected: []any{map[string]any{
				"name":                         "default",
				"automountServiceAccountToken": false,
			}},
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			rs, err := queries[tt.rule].Eval(context.Background(), rego.EvalInput(tt.input))
			require.NoError(t, err)
			require.Len(t, rs, 1)
			require.Len(t, rs[0].Expressions, 1)

			finding, ok := rs[0].Expressions[0].Value.(map[string]any)
			require.True(t, ok)
			assert.Equal(t, tt.evaluation, finding["evaluation"])
			evidence, ok := finding["evidence"].(map[string]any)
			require.True(t, ok)
			assert.Equal(t, tt.expected, evidence[tt.key])
		})
	}
}
