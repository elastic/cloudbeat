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

package awslib

import (
	"testing"

	"github.com/aws/aws-sdk-go-v2/aws"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestGetClient(t *testing.T) {
	type args struct {
		region *string
		list   map[string]any
	}
	tests := []struct {
		name    string
		args    args
		want    any
		wantErr bool
	}{
		{
			name:    "Client not found",
			wantErr: true,
			args: args{
				region: aws.String("eu-east-1"),
				list:   map[string]any{},
			},
		},
		{
			name: "Client found",
			args: args{
				region: aws.String("eu-east-1"),
				list: map[string]any{
					"eu-east-1": struct{}{},
				},
			},
			want: struct{}{},
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got, err := GetClient(tt.args.region, tt.args.list)
			if tt.wantErr {
				require.Error(t, err)
				return
			}
			require.NoError(t, err)
			assert.Equal(t, tt.want, got)
		})
	}
}

func TestPartitionFromRegion(t *testing.T) {
	tests := map[string]string{
		"":              "aws",
		"global":        "aws",
		"us-east-1":     "aws",
		"eu-west-1":     "aws",
		"us-gov-east-1": "aws-us-gov",
		"us-gov-west-1": "aws-us-gov",
		"cn-north-1":    "aws-cn",
	}
	for region, want := range tests {
		t.Run(region, func(t *testing.T) {
			assert.Equal(t, want, PartitionFromRegion(region))
		})
	}
}

func TestGetDefaultClient(t *testing.T) {
	tests := []struct {
		name    string
		list    map[string]string
		want    string
		wantErr error
	}{
		{
			name: "falls back to the first region in sorted order",
			list: map[string]string{"eu-west-1": "eu", "ap-south-1": "ap", "me-south-1": "me"},
			want: "ap",
		},
		{
			name: "prefers us-east-1",
			list: map[string]string{"us-east-1": "use1", "ap-south-1": "ap"},
			want: "use1",
		},
		{
			name: "prefers us-gov-east-1 over other gov regions",
			list: map[string]string{"us-gov-west-1": "west", "us-gov-east-1": "east"},
			want: "east",
		},
		{
			name:    "empty map",
			list:    map[string]string{},
			wantErr: ErrClientNotFound,
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got, err := GetDefaultClient(tt.list)
			if tt.wantErr != nil {
				require.ErrorIs(t, err, tt.wantErr)
				return
			}
			require.NoError(t, err)
			assert.Equal(t, tt.want, got)
		})
	}
}

func TestDefaultRegionForPartition(t *testing.T) {
	tests := map[string]string{
		"us-gov-west-1": "us-gov-east-1",
		"eu-west-1":     "us-east-1",
		"":              "us-east-1",
	}
	for region, want := range tests {
		t.Run(region, func(t *testing.T) {
			assert.Equal(t, want, DefaultRegionForPartition(region))
		})
	}
}
