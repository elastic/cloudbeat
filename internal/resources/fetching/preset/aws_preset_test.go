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

package preset

import (
	"testing"

	"github.com/aws/aws-sdk-go-v2/aws"
	"github.com/aws/aws-sdk-go-v2/credentials"
	"github.com/samber/lo"
	"github.com/stretchr/testify/assert"

	"github.com/elastic/cloudbeat/internal/dataprovider/providers/cloud"
	"github.com/elastic/cloudbeat/internal/resources/fetching"
	"github.com/elastic/cloudbeat/internal/resources/providers/awslib"
	"github.com/elastic/cloudbeat/internal/resources/utils/testhelper"
	"github.com/elastic/cloudbeat/internal/statushandler"
)

func TestNewCisAwsFetchers_NoRegionsKeepsFetchers(t *testing.T) {
	testhelper.SkipLong(t)

	cfg := aws.Config{
		Region:      "us-east-1",
		Credentials: credentials.NewStaticCredentialsProvider("keyid", "key", ""),
	}

	m := NewCisAwsFetchers(
		t.Context(),
		testhelper.NewLogger(t),
		cfg,
		make(chan fetching.ResourceInfo),
		&cloud.Identity{Account: "test-account"},
		statushandler.NewMockStatusHandlerAPI(t),
		awslib.ResolvedRegions{},
	)

	assert.ElementsMatch(t, []string{
		fetching.IAMType,
		fetching.KmsType,
		fetching.TrailType,
		fetching.AwsMonitoringType,
		fetching.EC2NetworkingType,
		fetching.RdsType,
		fetching.S3Type,
	}, lo.Keys(m))
}
