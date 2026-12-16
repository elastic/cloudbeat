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

package s3

import (
	"errors"
	"testing"

	"github.com/aws/aws-sdk-go-v2/aws"
	s3Client "github.com/aws/aws-sdk-go-v2/service/s3"
	"github.com/aws/aws-sdk-go-v2/service/s3/types"
	"github.com/aws/aws-sdk-go-v2/service/s3control"
	s3ControlTypes "github.com/aws/aws-sdk-go-v2/service/s3control/types"
	"github.com/aws/smithy-go"
	"github.com/stretchr/testify/mock"
	"github.com/stretchr/testify/suite"

	"github.com/elastic/cloudbeat/internal/resources/providers/awslib"
	"github.com/elastic/cloudbeat/internal/resources/utils/testhelper"
)

type ProviderTestSuite struct {
	suite.Suite
}
type (
	mocks                         [2][]any
	s3ClientMockReturnVals        map[string][]mocks
	s3ControlClientMockReturnVals map[string]mocks
)

func TestProviderTestSuite(t *testing.T) {
	s := new(ProviderTestSuite)
	suite.Run(t, s)
}

func (s *ProviderTestSuite) SetupTest() {}

func (s *ProviderTestSuite) TearDownTest() {}

var (
	bucketName                                        = "MyBucket"
	secondBucketName                                  = "MyAnotherBucket"
	region             types.BucketLocationConstraint = "eu-west-1"
	bucketPolicy       BucketPolicy                   = map[string]any{"foo": "bar"}
	bucketPolicyString                                = "{\"foo\": \"bar\"}"
)

func (s *ProviderTestSuite) TestProvider_DescribeBuckets() {
	tests := []struct {
		name                          string
		regions                       []string
		s3ClientMockReturnVals        s3ClientMockReturnVals
		s3ControlClientMockReturnVals s3ControlClientMockReturnVals
		expected                      []awslib.AwsResource
		expectError                   bool
	}{
		{
			name: "Should not return any S3 buckets when there aren't any",
			s3ClientMockReturnVals: s3ClientMockReturnVals{
				"ListBuckets": {{{mock.Anything, mock.Anything}, {&s3Client.ListBucketsOutput{Buckets: []types.Bucket{}}, nil}}},
			},
			s3ControlClientMockReturnVals: s3ControlClientMockReturnVals{},
			expected:                      []awslib.AwsResource(nil),
			expectError:                   false,
			regions:                       []string{awslib.DefaultRegion},
		},
		{
			name: "Should not return any S3 buckets when there is an error",
			s3ClientMockReturnVals: s3ClientMockReturnVals{
				"ListBuckets": {{{mock.Anything, mock.Anything}, {nil, errors.New("error")}}},
			},
			s3ControlClientMockReturnVals: s3ControlClientMockReturnVals{},
			expected:                      nil,
			expectError:                   true,
			regions:                       []string{awslib.DefaultRegion},
		},
		{
			name: "Should not return any S3 buckets when the Region can not be fetched",
			s3ClientMockReturnVals: s3ClientMockReturnVals{
				"ListBuckets":          {{{mock.Anything, mock.Anything}, {&s3Client.ListBucketsOutput{Buckets: []types.Bucket{{Name: &bucketName}}}, nil}}},
				"GetBucketEncryption":  {{{mock.Anything, mock.Anything}, {nil, errors.New("bla")}}},
				"GetBucketLocation":    {{{mock.Anything, mock.Anything}, {nil, errors.New("bla")}}},
				"GetBucketPolicy":      {{{mock.Anything, mock.Anything}, {nil, errors.New("bla")}}},
				"GetBucketVersioning":  {{{mock.Anything, mock.Anything}, {nil, errors.New("bla")}}},
				"GetPublicAccessBlock": {{{mock.Anything, mock.Anything}, {nil, errors.New("bla")}}},
			},
			s3ControlClientMockReturnVals: s3ControlClientMockReturnVals{"GetPublicAccessBlock": {{mock.Anything, mock.Anything}, {nil, errors.New("bla")}}},
			expected:                      nil,
			expectError:                   false,
			regions:                       []string{awslib.DefaultRegion},
		},
		{
			name: "Should return an S3 bucket without encryption, policy, versioning, and public access block config",
			s3ClientMockReturnVals: s3ClientMockReturnVals{
				"ListBuckets":          {{{mock.Anything, mock.Anything}, {&s3Client.ListBucketsOutput{Buckets: []types.Bucket{{Name: &bucketName}}}, nil}}},
				"GetBucketEncryption":  {{{mock.Anything, mock.Anything}, {nil, errors.New("bla")}}},
				"GetBucketLocation":    {{{mock.Anything, mock.Anything}, {&s3Client.GetBucketLocationOutput{LocationConstraint: ""}, nil}}},
				"GetBucketPolicy":      {{{mock.Anything, mock.Anything}, {nil, errors.New("bla")}}},
				"GetBucketVersioning":  {{{mock.Anything, mock.Anything}, {nil, errors.New("bla")}}},
				"GetPublicAccessBlock": {{{mock.Anything, mock.Anything}, {nil, errors.New("bla")}}},
			},
			s3ControlClientMockReturnVals: s3ControlClientMockReturnVals{"GetPublicAccessBlock": {{mock.Anything, mock.Anything}, {nil, errors.New("bla")}}},
			expected: []awslib.AwsResource{BucketDescription{
				Name:                                  bucketName,
				SSEAlgorithm:                          nil,
				BucketPolicy:                          map[string]any(nil),
				BucketVersioning:                      nil,
				PublicAccessBlockConfiguration:        nil,
				AccountPublicAccessBlockConfiguration: nil,
				Region:                                awslib.DefaultRegion,
			}},
			expectError: false,
			regions:     []string{awslib.DefaultRegion},
		},
		{
			name: "Should skip an S3 bucket whose region has no client",
			s3ClientMockReturnVals: s3ClientMockReturnVals{
				"ListBuckets":       {{{mock.Anything, mock.Anything}, {&s3Client.ListBucketsOutput{Buckets: []types.Bucket{{Name: &bucketName}}}, nil}}},
				"GetBucketLocation": {{{mock.Anything, mock.Anything}, {&s3Client.GetBucketLocationOutput{LocationConstraint: region}, nil}}},
			},
			s3ControlClientMockReturnVals: s3ControlClientMockReturnVals{"GetPublicAccessBlock": {{mock.Anything, mock.Anything}, {nil, errors.New("bla")}}},
			expected:                      []awslib.AwsResource(nil),
			expectError:                   false,
			regions:                       []string{awslib.DefaultRegion},
		},
		{
			name: "Should return an S3 bucket with encryption",
			s3ClientMockReturnVals: s3ClientMockReturnVals{
				"ListBuckets": {{{mock.Anything, mock.Anything}, {&s3Client.ListBucketsOutput{Buckets: []types.Bucket{{Name: &bucketName}}}, nil}}},
				"GetBucketEncryption": {{{mock.Anything, mock.Anything}, {&s3Client.GetBucketEncryptionOutput{
					ServerSideEncryptionConfiguration: &types.ServerSideEncryptionConfiguration{
						Rules: []types.ServerSideEncryptionRule{
							{ApplyServerSideEncryptionByDefault: &types.ServerSideEncryptionByDefault{SSEAlgorithm: "AES256"}},
						},
					},
				}, nil}}},
				"GetBucketLocation":    {{{mock.Anything, mock.Anything}, {&s3Client.GetBucketLocationOutput{LocationConstraint: region}, nil}}},
				"GetBucketPolicy":      {{{mock.Anything, mock.Anything}, {nil, errors.New("bla")}}},
				"GetBucketVersioning":  {{{mock.Anything, mock.Anything}, {nil, errors.New("bla")}}},
				"GetPublicAccessBlock": {{{mock.Anything, mock.Anything}, {nil, errors.New("bla")}}},
			},
			s3ControlClientMockReturnVals: s3ControlClientMockReturnVals{"GetPublicAccessBlock": {{mock.Anything, mock.Anything}, {nil, errors.New("bla")}}},
			expected: []awslib.AwsResource{BucketDescription{
				Name:                                  bucketName,
				SSEAlgorithm:                          aws.String("AES256"),
				BucketPolicy:                          map[string]any(nil),
				BucketVersioning:                      nil,
				PublicAccessBlockConfiguration:        nil,
				AccountPublicAccessBlockConfiguration: nil,
				Region:                                string(region),
			}},
			expectError: false,
			regions:     []string{awslib.DefaultRegion, string(region)},
		},
		{
			name: "Should return an S3 bucket with bucket policy",
			s3ClientMockReturnVals: s3ClientMockReturnVals{
				"ListBuckets":          {{{mock.Anything, mock.Anything}, {&s3Client.ListBucketsOutput{Buckets: []types.Bucket{{Name: &bucketName}}}, nil}}},
				"GetBucketEncryption":  {{{mock.Anything, mock.Anything}, {nil, &smithy.GenericAPIError{Code: EncryptionNotFoundCode}}}},
				"GetBucketLocation":    {{{mock.Anything, mock.Anything}, {&s3Client.GetBucketLocationOutput{LocationConstraint: region}, nil}}},
				"GetBucketPolicy":      {{{mock.Anything, mock.Anything}, {&s3Client.GetBucketPolicyOutput{Policy: &bucketPolicyString}, nil}}},
				"GetBucketVersioning":  {{{mock.Anything, mock.Anything}, {nil, errors.New("bla")}}},
				"GetPublicAccessBlock": {{{mock.Anything, mock.Anything}, {nil, errors.New("bla")}}},
			},
			s3ControlClientMockReturnVals: s3ControlClientMockReturnVals{"GetPublicAccessBlock": {{mock.Anything, mock.Anything}, {nil, errors.New("bla")}}},
			expected: []awslib.AwsResource{BucketDescription{
				Name:                                  bucketName,
				SSEAlgorithm:                          aws.String(NoEncryptionMessage),
				BucketPolicy:                          bucketPolicy,
				BucketVersioning:                      nil,
				PublicAccessBlockConfiguration:        nil,
				AccountPublicAccessBlockConfiguration: nil,
				Region:                                string(region),
			}},
			expectError: false,
			regions:     []string{awslib.DefaultRegion, string(region)},
		},
		{
			name: "Should return an S3 bucket with bucket versioning",
			s3ClientMockReturnVals: s3ClientMockReturnVals{
				"ListBuckets":          {{{mock.Anything, mock.Anything}, {&s3Client.ListBucketsOutput{Buckets: []types.Bucket{{Name: &bucketName}}}, nil}}},
				"GetBucketEncryption":  {{{mock.Anything, mock.Anything}, {nil, errors.New("bla")}}},
				"GetBucketLocation":    {{{mock.Anything, mock.Anything}, {&s3Client.GetBucketLocationOutput{LocationConstraint: region}, nil}}},
				"GetBucketPolicy":      {{{mock.Anything, mock.Anything}, {nil, errors.New("bla")}}},
				"GetBucketVersioning":  {{{mock.Anything, mock.Anything}, {&s3Client.GetBucketVersioningOutput{Status: "Enabled", MFADelete: "Enabled"}, nil}}},
				"GetPublicAccessBlock": {{{mock.Anything, mock.Anything}, {nil, errors.New("bla")}}},
			},
			s3ControlClientMockReturnVals: s3ControlClientMockReturnVals{"GetPublicAccessBlock": {{mock.Anything, mock.Anything}, {nil, errors.New("bla")}}},
			expected: []awslib.AwsResource{BucketDescription{
				Name:                                  bucketName,
				SSEAlgorithm:                          nil,
				BucketPolicy:                          map[string]any(nil),
				BucketVersioning:                      &BucketVersioning{true, true},
				PublicAccessBlockConfiguration:        nil,
				AccountPublicAccessBlockConfiguration: nil,
				Region:                                string(region),
			}},
			expectError: false,
			regions:     []string{awslib.DefaultRegion, string(region)},
		},
		{
			name: "Should return an S3 bucket with public access block config",
			s3ClientMockReturnVals: s3ClientMockReturnVals{
				"ListBuckets":         {{{mock.Anything, mock.Anything}, {&s3Client.ListBucketsOutput{Buckets: []types.Bucket{{Name: &bucketName}}}, nil}}},
				"GetBucketEncryption": {{{mock.Anything, mock.Anything}, {nil, errors.New("bla")}}},
				"GetBucketLocation":   {{{mock.Anything, mock.Anything}, {&s3Client.GetBucketLocationOutput{LocationConstraint: region}, nil}}},
				"GetBucketPolicy":     {{{mock.Anything, mock.Anything}, {nil, errors.New("bla")}}},
				"GetBucketVersioning": {{{mock.Anything, mock.Anything}, {nil, errors.New("bla")}}},
				"GetPublicAccessBlock": {{{mock.Anything, mock.Anything}, {&s3Client.GetPublicAccessBlockOutput{
					PublicAccessBlockConfiguration: &types.PublicAccessBlockConfiguration{
						BlockPublicAcls:       aws.Bool(false),
						BlockPublicPolicy:     aws.Bool(false),
						IgnorePublicAcls:      aws.Bool(false),
						RestrictPublicBuckets: aws.Bool(false),
					},
				}, nil}}},
			},
			s3ControlClientMockReturnVals: s3ControlClientMockReturnVals{"GetPublicAccessBlock": {{mock.Anything, mock.Anything}, {nil, errors.New("bla")}}},
			expected: []awslib.AwsResource{BucketDescription{
				Name:             bucketName,
				SSEAlgorithm:     nil,
				BucketPolicy:     map[string]any(nil),
				BucketVersioning: nil,
				PublicAccessBlockConfiguration: &types.PublicAccessBlockConfiguration{
					BlockPublicAcls:       aws.Bool(false),
					BlockPublicPolicy:     aws.Bool(false),
					IgnorePublicAcls:      aws.Bool(false),
					RestrictPublicBuckets: aws.Bool(false),
				},
				AccountPublicAccessBlockConfiguration: nil,
				Region:                                string(region),
			}},
			expectError: false,
			regions:     []string{awslib.DefaultRegion, string(region)},
		},
		{
			name: "Should return an S3 bucket with account public access block config",
			s3ClientMockReturnVals: s3ClientMockReturnVals{
				"ListBuckets":          {{{mock.Anything, mock.Anything}, {&s3Client.ListBucketsOutput{Buckets: []types.Bucket{{Name: &bucketName}}}, nil}}},
				"GetBucketEncryption":  {{{mock.Anything, mock.Anything}, {nil, errors.New("bla")}}},
				"GetBucketLocation":    {{{mock.Anything, mock.Anything}, {&s3Client.GetBucketLocationOutput{LocationConstraint: region}, nil}}},
				"GetBucketPolicy":      {{{mock.Anything, mock.Anything}, {nil, errors.New("bla")}}},
				"GetBucketVersioning":  {{{mock.Anything, mock.Anything}, {nil, errors.New("bla")}}},
				"GetPublicAccessBlock": {{{mock.Anything, mock.Anything}, {nil, errors.New("bla")}}},
			},
			s3ControlClientMockReturnVals: s3ControlClientMockReturnVals{"GetPublicAccessBlock": {{mock.Anything, mock.Anything}, {&s3control.GetPublicAccessBlockOutput{
				PublicAccessBlockConfiguration: &s3ControlTypes.PublicAccessBlockConfiguration{
					BlockPublicAcls:       aws.Bool(false),
					BlockPublicPolicy:     aws.Bool(false),
					IgnorePublicAcls:      aws.Bool(false),
					RestrictPublicBuckets: aws.Bool(false),
				},
			}, nil}}},
			expected: []awslib.AwsResource{BucketDescription{
				Name:                           bucketName,
				SSEAlgorithm:                   nil,
				BucketPolicy:                   map[string]any(nil),
				BucketVersioning:               nil,
				PublicAccessBlockConfiguration: nil,
				AccountPublicAccessBlockConfiguration: &s3ControlTypes.PublicAccessBlockConfiguration{
					BlockPublicAcls:       aws.Bool(false),
					BlockPublicPolicy:     aws.Bool(false),
					IgnorePublicAcls:      aws.Bool(false),
					RestrictPublicBuckets: aws.Bool(false),
				},
				Region: string(region),
			}},
			expectError: false,
			regions:     []string{awslib.DefaultRegion, string(region)},
		},
		{
			name: "Should return two S3 buckets from different regions",
			s3ClientMockReturnVals: s3ClientMockReturnVals{
				"ListBuckets": {{{mock.Anything, mock.Anything}, {&s3Client.ListBucketsOutput{Buckets: []types.Bucket{{Name: &bucketName}, {Name: &secondBucketName}}}, nil}}},
				"GetBucketEncryption": {
					{{mock.Anything, &s3Client.GetBucketEncryptionInput{Bucket: &bucketName}}, {&s3Client.GetBucketEncryptionOutput{
						ServerSideEncryptionConfiguration: &types.ServerSideEncryptionConfiguration{
							Rules: []types.ServerSideEncryptionRule{
								{ApplyServerSideEncryptionByDefault: &types.ServerSideEncryptionByDefault{SSEAlgorithm: "AES256"}},
							},
						},
					}, nil}},
					{{mock.Anything, &s3Client.GetBucketEncryptionInput{Bucket: &secondBucketName}}, {&s3Client.GetBucketEncryptionOutput{
						ServerSideEncryptionConfiguration: &types.ServerSideEncryptionConfiguration{
							Rules: []types.ServerSideEncryptionRule{
								{ApplyServerSideEncryptionByDefault: &types.ServerSideEncryptionByDefault{SSEAlgorithm: "aws:kms"}},
							},
						},
					}, nil}},
				},
				"GetBucketLocation": {
					{{mock.Anything, &s3Client.GetBucketLocationInput{Bucket: &bucketName}}, {&s3Client.GetBucketLocationOutput{LocationConstraint: region}, nil}},
					{{mock.Anything, &s3Client.GetBucketLocationInput{Bucket: &secondBucketName}}, {&s3Client.GetBucketLocationOutput{LocationConstraint: ""}, nil}},
				},
				"GetBucketPolicy": {
					{{mock.Anything, &s3Client.GetBucketPolicyInput{Bucket: &bucketName}}, {&s3Client.GetBucketPolicyOutput{Policy: &bucketPolicyString}, nil}},
					{{mock.Anything, &s3Client.GetBucketPolicyInput{Bucket: &secondBucketName}}, {nil, errors.New("bla")}},
				},
				"GetBucketVersioning": {
					{{mock.Anything, &s3Client.GetBucketVersioningInput{Bucket: &bucketName}}, {&s3Client.GetBucketVersioningOutput{Status: "Enabled", MFADelete: "Enabled"}, nil}},
					{{mock.Anything, &s3Client.GetBucketVersioningInput{Bucket: &secondBucketName}}, {&s3Client.GetBucketVersioningOutput{Status: "Suspended", MFADelete: "Disabled"}, nil}},
				},
				"GetPublicAccessBlock": {
					{{mock.Anything, &s3Client.GetPublicAccessBlockInput{Bucket: &bucketName}}, {&s3Client.GetPublicAccessBlockOutput{
						PublicAccessBlockConfiguration: &types.PublicAccessBlockConfiguration{
							BlockPublicAcls:       aws.Bool(false),
							BlockPublicPolicy:     aws.Bool(false),
							IgnorePublicAcls:      aws.Bool(false),
							RestrictPublicBuckets: aws.Bool(false),
						},
					}, nil}},
					{{mock.Anything, &s3Client.GetPublicAccessBlockInput{Bucket: &secondBucketName}}, {&s3Client.GetPublicAccessBlockOutput{
						PublicAccessBlockConfiguration: &types.PublicAccessBlockConfiguration{
							BlockPublicAcls:       aws.Bool(true),
							BlockPublicPolicy:     aws.Bool(true),
							IgnorePublicAcls:      aws.Bool(true),
							RestrictPublicBuckets: aws.Bool(true),
						},
					}, nil}},
				},
			},
			s3ControlClientMockReturnVals: s3ControlClientMockReturnVals{"GetPublicAccessBlock": {{mock.Anything, mock.Anything}, {&s3control.GetPublicAccessBlockOutput{
				PublicAccessBlockConfiguration: &s3ControlTypes.PublicAccessBlockConfiguration{
					BlockPublicAcls:       aws.Bool(false),
					BlockPublicPolicy:     aws.Bool(false),
					IgnorePublicAcls:      aws.Bool(false),
					RestrictPublicBuckets: aws.Bool(false),
				},
			}, nil}}},
			expected: []awslib.AwsResource{
				BucketDescription{
					Name:             bucketName,
					SSEAlgorithm:     aws.String("AES256"),
					BucketPolicy:     bucketPolicy,
					BucketVersioning: &BucketVersioning{true, true},
					PublicAccessBlockConfiguration: &types.PublicAccessBlockConfiguration{
						BlockPublicAcls:       aws.Bool(false),
						BlockPublicPolicy:     aws.Bool(false),
						IgnorePublicAcls:      aws.Bool(false),
						RestrictPublicBuckets: aws.Bool(false),
					},
					AccountPublicAccessBlockConfiguration: &s3ControlTypes.PublicAccessBlockConfiguration{
						BlockPublicAcls:       aws.Bool(false),
						BlockPublicPolicy:     aws.Bool(false),
						IgnorePublicAcls:      aws.Bool(false),
						RestrictPublicBuckets: aws.Bool(false),
					},
					Region: string(region),
				},
				BucketDescription{
					Name:             secondBucketName,
					SSEAlgorithm:     aws.String("aws:kms"),
					BucketPolicy:     map[string]any(nil),
					BucketVersioning: &BucketVersioning{false, false},
					PublicAccessBlockConfiguration: &types.PublicAccessBlockConfiguration{
						BlockPublicAcls:       aws.Bool(true),
						BlockPublicPolicy:     aws.Bool(true),
						IgnorePublicAcls:      aws.Bool(true),
						RestrictPublicBuckets: aws.Bool(true),
					},
					AccountPublicAccessBlockConfiguration: &s3ControlTypes.PublicAccessBlockConfiguration{
						BlockPublicAcls:       aws.Bool(false),
						BlockPublicPolicy:     aws.Bool(false),
						IgnorePublicAcls:      aws.Bool(false),
						RestrictPublicBuckets: aws.Bool(false),
					},
					Region: awslib.DefaultRegion,
				},
			},
			expectError: false,
			regions:     []string{awslib.DefaultRegion, string(region)},
		},
		{
			name: "Should return two S3 buckets from the same Region",
			s3ClientMockReturnVals: s3ClientMockReturnVals{
				"ListBuckets": {{{mock.Anything, mock.Anything}, {&s3Client.ListBucketsOutput{Buckets: []types.Bucket{{Name: &bucketName}, {Name: &secondBucketName}}}, nil}}},
				"GetBucketEncryption": {
					{{mock.Anything, &s3Client.GetBucketEncryptionInput{Bucket: &bucketName}}, {&s3Client.GetBucketEncryptionOutput{
						ServerSideEncryptionConfiguration: &types.ServerSideEncryptionConfiguration{
							Rules: []types.ServerSideEncryptionRule{
								{ApplyServerSideEncryptionByDefault: &types.ServerSideEncryptionByDefault{SSEAlgorithm: "AES256"}},
							},
						},
					}, nil}},
					{{mock.Anything, &s3Client.GetBucketEncryptionInput{Bucket: &secondBucketName}}, {&s3Client.GetBucketEncryptionOutput{
						ServerSideEncryptionConfiguration: &types.ServerSideEncryptionConfiguration{
							Rules: []types.ServerSideEncryptionRule{
								{ApplyServerSideEncryptionByDefault: &types.ServerSideEncryptionByDefault{SSEAlgorithm: "aws:kms"}},
							},
						},
					}, nil}},
				},
				"GetBucketLocation": {
					{{mock.Anything, &s3Client.GetBucketLocationInput{Bucket: &bucketName}}, {&s3Client.GetBucketLocationOutput{LocationConstraint: ""}, nil}},
					{{mock.Anything, &s3Client.GetBucketLocationInput{Bucket: &secondBucketName}}, {&s3Client.GetBucketLocationOutput{LocationConstraint: ""}, nil}},
				},
				"GetBucketPolicy": {
					{{mock.Anything, &s3Client.GetBucketPolicyInput{Bucket: &bucketName}}, {&s3Client.GetBucketPolicyOutput{Policy: &bucketPolicyString}, nil}},
					{{mock.Anything, &s3Client.GetBucketPolicyInput{Bucket: &secondBucketName}}, {nil, errors.New("bla")}},
				},
				"GetBucketVersioning": {
					{{mock.Anything, &s3Client.GetBucketVersioningInput{Bucket: &bucketName}}, {&s3Client.GetBucketVersioningOutput{Status: "Enabled", MFADelete: "Enabled"}, nil}},
					{{mock.Anything, &s3Client.GetBucketVersioningInput{Bucket: &secondBucketName}}, {&s3Client.GetBucketVersioningOutput{Status: "Suspended", MFADelete: "Disabled"}, nil}},
				},
				"GetPublicAccessBlock": {
					{{mock.Anything, &s3Client.GetPublicAccessBlockInput{Bucket: &bucketName}}, {&s3Client.GetPublicAccessBlockOutput{
						PublicAccessBlockConfiguration: &types.PublicAccessBlockConfiguration{
							BlockPublicAcls:       aws.Bool(false),
							BlockPublicPolicy:     aws.Bool(false),
							IgnorePublicAcls:      aws.Bool(false),
							RestrictPublicBuckets: aws.Bool(false),
						},
					}, nil}},
					{{mock.Anything, &s3Client.GetPublicAccessBlockInput{Bucket: &secondBucketName}}, {&s3Client.GetPublicAccessBlockOutput{
						PublicAccessBlockConfiguration: &types.PublicAccessBlockConfiguration{
							BlockPublicAcls:       aws.Bool(true),
							BlockPublicPolicy:     aws.Bool(true),
							IgnorePublicAcls:      aws.Bool(true),
							RestrictPublicBuckets: aws.Bool(true),
						},
					}, nil}},
				},
			},
			s3ControlClientMockReturnVals: s3ControlClientMockReturnVals{"GetPublicAccessBlock": {{mock.Anything, mock.Anything}, {&s3control.GetPublicAccessBlockOutput{
				PublicAccessBlockConfiguration: &s3ControlTypes.PublicAccessBlockConfiguration{
					BlockPublicAcls:       aws.Bool(false),
					BlockPublicPolicy:     aws.Bool(false),
					IgnorePublicAcls:      aws.Bool(false),
					RestrictPublicBuckets: aws.Bool(false),
				},
			}, nil}}},
			expected: []awslib.AwsResource{
				BucketDescription{
					Name:             bucketName,
					SSEAlgorithm:     aws.String("AES256"),
					BucketPolicy:     bucketPolicy,
					BucketVersioning: &BucketVersioning{true, true},
					PublicAccessBlockConfiguration: &types.PublicAccessBlockConfiguration{
						BlockPublicAcls:       aws.Bool(false),
						BlockPublicPolicy:     aws.Bool(false),
						IgnorePublicAcls:      aws.Bool(false),
						RestrictPublicBuckets: aws.Bool(false),
					},
					AccountPublicAccessBlockConfiguration: &s3ControlTypes.PublicAccessBlockConfiguration{
						BlockPublicAcls:       aws.Bool(false),
						BlockPublicPolicy:     aws.Bool(false),
						IgnorePublicAcls:      aws.Bool(false),
						RestrictPublicBuckets: aws.Bool(false),
					},
					Region: awslib.DefaultRegion,
				},
				BucketDescription{
					Name:             secondBucketName,
					SSEAlgorithm:     aws.String("aws:kms"),
					BucketPolicy:     map[string]any(nil),
					BucketVersioning: &BucketVersioning{false, false},
					PublicAccessBlockConfiguration: &types.PublicAccessBlockConfiguration{
						BlockPublicAcls:       aws.Bool(true),
						BlockPublicPolicy:     aws.Bool(true),
						IgnorePublicAcls:      aws.Bool(true),
						RestrictPublicBuckets: aws.Bool(true),
					},
					AccountPublicAccessBlockConfiguration: &s3ControlTypes.PublicAccessBlockConfiguration{
						BlockPublicAcls:       aws.Bool(false),
						BlockPublicPolicy:     aws.Bool(false),
						IgnorePublicAcls:      aws.Bool(false),
						RestrictPublicBuckets: aws.Bool(false),
					},
					Region: awslib.DefaultRegion,
				},
			},
			expectError: false,
			regions:     []string{awslib.DefaultRegion},
		},
	}

	for _, test := range tests {
		s3ClientMock := &MockClient{}
		for funcName, returnVals := range test.s3ClientMockReturnVals {
			for _, vals := range returnVals {
				s3ClientMock.On(funcName, vals[0]...).Return(vals[1]...).Once()
			}
		}

		controlClient := &MockControlClient{}
		for funcName, vals := range test.s3ControlClientMockReturnVals {
			controlClient.On(funcName, vals[0]...).Return(vals[1]...).Once()
		}

		s3Provider := Provider{
			log:           testhelper.NewLogger(s.T()),
			clients:       testhelper.CreateMockClients[Client](s3ClientMock, test.regions),
			controlClient: controlClient,
			accountId:     "asd",
			defaultRegion: awslib.DefaultRegion,
		}

		t := s.T()
		ctx := t.Context()

		results, err := s3Provider.DescribeBuckets(ctx)
		if test.expectError {
			s.Require().Error(err)
		} else {
			s.Require().NoError(err)
		}

		// Using `ElementsMatch` instead of the usual `Equals` since iterating over the regions map does not produce a
		//	guaranteed order
		s.ElementsMatch(test.expected, results, "Test '%s' failed, elements do not match", test.name)
	}
}

func (s *ProviderTestSuite) TestProvider_DescribeBuckets_RegionsWithoutClient() {
	euBucket, emptyBucket, usWestBucket := "eu-bucket", "empty-location-bucket", "us-west-bucket"

	tests := []struct {
		name          string
		regions       []string
		defaultRegion string
		buckets       map[string]types.BucketLocationConstraint
		expected      []string
		expectedRegs  []string
	}{
		{
			name:          "Should only describe buckets in regions that have a client",
			regions:       []string{"eu-west-1"},
			defaultRegion: awslib.DefaultRegion,
			buckets: map[string]types.BucketLocationConstraint{
				euBucket:     "eu-west-1",
				emptyBucket:  "",
				usWestBucket: "us-west-2",
			},
			expected:     []string{euBucket},
			expectedRegs: []string{"eu-west-1"},
		},
		{
			name:          "Should report an empty location as us-east-1 when it has a client",
			regions:       []string{awslib.DefaultRegion, "eu-west-1"},
			defaultRegion: awslib.DefaultRegion,
			buckets:       map[string]types.BucketLocationConstraint{emptyBucket: ""},
			expected:      []string{emptyBucket},
			expectedRegs:  []string{awslib.DefaultRegion},
		},
		{
			name:          "Should take the partition from the default region, not from the clients",
			regions:       []string{"us-gov-west-1"},
			defaultRegion: awslib.DefaultGovRegion,
			buckets:       map[string]types.BucketLocationConstraint{emptyBucket: ""},
			expected:      nil,
			expectedRegs:  nil,
		},
	}

	for _, test := range tests {
		s.Run(test.name, func() {
			s3ClientMock := &MockClient{}
			var listed []types.Bucket
			for _, name := range []string{euBucket, emptyBucket, usWestBucket} {
				location, ok := test.buckets[name]
				if !ok {
					continue
				}
				listed = append(listed, types.Bucket{Name: aws.String(name)})
				s3ClientMock.On("GetBucketLocation", mock.Anything, &s3Client.GetBucketLocationInput{Bucket: aws.String(name)}).
					Return(&s3Client.GetBucketLocationOutput{LocationConstraint: location}, nil).Once()
			}
			s3ClientMock.On("ListBuckets", mock.Anything, mock.Anything).Return(&s3Client.ListBucketsOutput{Buckets: listed}, nil).Once()

			// Only the buckets expected to be described get per-bucket calls. Any call for another bucket has no
			// expectation registered, so the mock fails the test.
			for _, name := range test.expected {
				s3ClientMock.On("GetBucketEncryption", mock.Anything, &s3Client.GetBucketEncryptionInput{Bucket: aws.String(name)}).Return(nil, errors.New("bla")).Once()
				s3ClientMock.On("GetBucketPolicy", mock.Anything, &s3Client.GetBucketPolicyInput{Bucket: aws.String(name)}).Return(nil, errors.New("bla")).Once()
				s3ClientMock.On("GetBucketVersioning", mock.Anything, &s3Client.GetBucketVersioningInput{Bucket: aws.String(name)}).Return(nil, errors.New("bla")).Once()
				s3ClientMock.On("GetPublicAccessBlock", mock.Anything, &s3Client.GetPublicAccessBlockInput{Bucket: aws.String(name)}).Return(nil, errors.New("bla")).Once()
			}

			controlClient := &MockControlClient{}
			controlClient.On("GetPublicAccessBlock", mock.Anything, mock.Anything).Return(nil, errors.New("bla")).Maybe()

			p := Provider{
				log:           testhelper.NewLogger(s.T()),
				clients:       testhelper.CreateMockClients[Client](s3ClientMock, test.regions),
				controlClient: controlClient,
				accountId:     "asd",
				defaultRegion: test.defaultRegion,
			}

			results, err := p.DescribeBuckets(s.T().Context())
			s.Require().NoError(err)

			var names, regions []string
			for _, r := range results {
				names = append(names, r.GetResourceName())
				regions = append(regions, r.GetRegion())
			}
			s.ElementsMatch(test.expected, names)
			s.ElementsMatch(test.expectedRegs, regions)
			s3ClientMock.AssertExpectations(s.T())
		})
	}
}

// GetBucketLocation answers "EU" for a legacy bucket in eu-west-1 (Ireland).
func (s *ProviderTestSuite) TestProvider_DescribeBuckets_LegacyEULocation() {
	legacyBucket := "legacy-eu-bucket"

	tests := []struct {
		name     string
		regions  []string
		expected []string
	}{
		{
			name:     "Should report a bucket with the EU location in eu-west-1 through the eu-west-1 client",
			regions:  []string{awslib.DefaultRegion, "eu-west-1"},
			expected: []string{"eu-west-1"},
		},
		{
			name:     "Should skip a bucket with the EU location when eu-west-1 has no client",
			regions:  []string{awslib.DefaultRegion, "eu-central-1"},
			expected: nil,
		},
	}

	for _, test := range tests {
		s.Run(test.name, func() {
			defaultClient := &MockClient{}
			defaultClient.On("ListBuckets", mock.Anything, mock.Anything).
				Return(&s3Client.ListBucketsOutput{Buckets: []types.Bucket{{Name: aws.String(legacyBucket)}}}, nil).Once()
			defaultClient.On("GetBucketLocation", mock.Anything, &s3Client.GetBucketLocationInput{Bucket: aws.String(legacyBucket)}).
				Return(&s3Client.GetBucketLocationOutput{LocationConstraint: types.BucketLocationConstraintEu}, nil).Once()

			// Each other region has its own mock. Only the eu-west-1 one expects the per-bucket calls; a call on any
			// other client has no expectation registered, so the mock fails the test.
			clients := map[string]Client{awslib.DefaultRegion: defaultClient}
			regionClients := map[string]*MockClient{}
			for _, region := range test.regions[1:] {
				c := &MockClient{}
				regionClients[region] = c
				clients[region] = c
			}
			if euClient, ok := regionClients["eu-west-1"]; ok {
				euClient.On("GetBucketEncryption", mock.Anything, &s3Client.GetBucketEncryptionInput{Bucket: aws.String(legacyBucket)}).Return(nil, errors.New("bla")).Once()
				euClient.On("GetBucketPolicy", mock.Anything, &s3Client.GetBucketPolicyInput{Bucket: aws.String(legacyBucket)}).Return(nil, errors.New("bla")).Once()
				euClient.On("GetBucketVersioning", mock.Anything, &s3Client.GetBucketVersioningInput{Bucket: aws.String(legacyBucket)}).Return(nil, errors.New("bla")).Once()
				euClient.On("GetPublicAccessBlock", mock.Anything, &s3Client.GetPublicAccessBlockInput{Bucket: aws.String(legacyBucket)}).Return(nil, errors.New("bla")).Once()
			}

			controlClient := &MockControlClient{}
			controlClient.On("GetPublicAccessBlock", mock.Anything, mock.Anything).Return(nil, errors.New("bla")).Maybe()

			p := Provider{
				log:           testhelper.NewLogger(s.T()),
				clients:       clients,
				controlClient: controlClient,
				accountId:     "asd",
				defaultRegion: awslib.DefaultRegion,
			}

			results, err := p.DescribeBuckets(s.T().Context())
			s.Require().NoError(err)

			var regions []string
			for _, r := range results {
				s.Equal(legacyBucket, r.GetResourceName())
				regions = append(regions, r.GetRegion())
			}
			s.Equal(test.expected, regions)
			defaultClient.AssertExpectations(s.T())
			for _, c := range regionClients {
				c.AssertExpectations(s.T())
			}
		})
	}
}
