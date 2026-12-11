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

package awsfetcher

import (
	"context"

	"github.com/aws/aws-sdk-go-v2/aws"

	"github.com/elastic/cloudbeat/internal/dataprovider/providers/cloud"
	"github.com/elastic/cloudbeat/internal/infra/clog"
	"github.com/elastic/cloudbeat/internal/inventory"
	"github.com/elastic/cloudbeat/internal/resources/providers/awslib"
	"github.com/elastic/cloudbeat/internal/resources/providers/awslib/ec2"
	"github.com/elastic/cloudbeat/internal/resources/providers/awslib/eks"
	"github.com/elastic/cloudbeat/internal/resources/providers/awslib/elb"
	elbv2 "github.com/elastic/cloudbeat/internal/resources/providers/awslib/elb_v2"
	"github.com/elastic/cloudbeat/internal/resources/providers/awslib/iam"
	"github.com/elastic/cloudbeat/internal/resources/providers/awslib/lambda"
	"github.com/elastic/cloudbeat/internal/resources/providers/awslib/rds"
	"github.com/elastic/cloudbeat/internal/resources/providers/awslib/route53"
	"github.com/elastic/cloudbeat/internal/resources/providers/awslib/s3"
	"github.com/elastic/cloudbeat/internal/resources/providers/awslib/sns"
	"github.com/elastic/cloudbeat/internal/statushandler"
)

func New(ctx context.Context, logger *clog.Logger, identity *cloud.Identity, cfg aws.Config, statusHandler statushandler.StatusHandlerAPI, regions awslib.ResolvedRegions) []inventory.AssetFetcher {
	ec2Provider := ec2.NewEC2Provider(ctx, logger, identity.Account, cfg, &awslib.MultiRegionClientFactory[ec2.Client]{Regions: regions.Included, RegionsUnverified: regions.Unverified})
	eksProvider := eks.NewProvider(ctx, logger, cfg, &awslib.MultiRegionClientFactory[eks.Client]{Regions: regions.Included, RegionsUnverified: regions.Unverified})
	elbProvider := elb.NewElbProvider(ctx, logger, identity.Account, cfg, &awslib.MultiRegionClientFactory[elb.Client]{Regions: regions.Included, RegionsUnverified: regions.Unverified})
	elbv2Provider := elbv2.NewElbV2Provider(ctx, logger, cfg, &awslib.MultiRegionClientFactory[elbv2.Client]{Regions: regions.Included, RegionsUnverified: regions.Unverified})
	iamProvider := iam.NewIAMProvider(ctx, logger, cfg, &awslib.MultiRegionClientFactory[iam.AccessAnalyzerClient]{Regions: regions.Included, RegionsUnverified: regions.Unverified})
	lambdaProvider := lambda.NewLambdaProvider(ctx, logger, cfg, &awslib.MultiRegionClientFactory[lambda.Client]{Regions: regions.Included, RegionsUnverified: regions.Unverified})
	rdsProvider := rds.NewProvider(ctx, logger, cfg, &awslib.MultiRegionClientFactory[rds.Client]{Regions: regions.Included, RegionsUnverified: regions.Unverified}, ec2Provider)
	route53Provider := route53.NewProvider(logger, cfg)
	s3Provider := s3.NewProvider(ctx, logger, cfg, &awslib.MultiRegionClientFactory[s3.Client]{Regions: regions.Included, RegionsUnverified: regions.Unverified}, identity.Account)
	snsProvider := sns.NewSNSProvider(ctx, logger, cfg, &awslib.MultiRegionClientFactory[sns.Client]{Regions: regions.Included, RegionsUnverified: regions.Unverified})

	return []inventory.AssetFetcher{
		newEc2InstancesFetcher(logger, identity, ec2Provider, iamProvider, statusHandler),
		newEKSFetcher(logger, identity, eksProvider, statusHandler),
		newElbFetcher(logger, identity, elbProvider, elbv2Provider, statusHandler),
		newIamPolicyFetcher(logger, identity, iamProvider, statusHandler),
		newIamRoleFetcher(logger, identity, iamProvider, statusHandler),
		newIamUserFetcher(logger, identity, iamProvider, statusHandler),
		newLambdaFetcher(logger, identity, lambdaProvider, statusHandler),
		newNetworkingFetcher(logger, identity, ec2Provider, statusHandler),
		newRDSFetcher(logger, identity, rdsProvider, statusHandler),
		newRoute53Fetcher(logger, identity, route53Provider, statusHandler),
		newS3BucketFetcher(logger, identity, s3Provider, statusHandler),
		newSNSFetcher(logger, identity, snsProvider, statusHandler),
	}
}
