#!/bin/bash
set -euo pipefail

function upload_file() {
    local local_file=${1:?Missing local file name}
    local remote_file_prefix=${2:?Missing remote file name}
    local cft_version=${3:?Missing version}
    local cft_version_zero_patch="${cft_version%.*}.0"
    local remote_file="${remote_file_prefix}-${cft_version_zero_patch}.${local_file##*.}"

    sed --in-place'' "s/CFT_VERSION/$cft_version/g" "$local_file"

    local s3_file="s3://elastic-cspm-cft/$remote_file"
    echo "Uploading $local_file to $s3_file"
    aws s3 cp "$local_file" "$s3_file"
}

version=$(grep defaultBeatVersion version/version.go | cut -f2 -d "\"")

upload_file deploy/cloudformation/elastic-agent-ec2-cnvm.yml \
    "cloudformation-cnvm" \
    "${version}"
upload_file deploy/cloudformation/elastic-agent-ec2-cspm.yml \
    "cloudformation-cspm-single-account" \
    "${version}"
upload_file deploy/cloudformation/elastic-agent-ec2-cspm-organization.yml \
    "cloudformation-cspm-organization-account" \
    "${version}"
upload_file deploy/cloudformation/elastic-agent-direct-access-key-cspm.yml \
    "cloudformation-cspm-direct-access-key-single-account" \
    "${version}"
upload_file deploy/cloudformation/elastic-agent-direct-access-key-cspm-organization.yml \
    "cloudformation-cspm-direct-access-key-organization-account" \
    "${version}"
upload_file deploy/cloudformation/cloud-connectors-remote-role.yml \
    "cloudformation-cloud-connectors-single-account" \
    "${version}"
upload_file deploy/cloudformation/cloud-connectors-remote-role-organization.yml \
    "cloudformation-cloud-connectors-organization-account" \
    "${version}"

upload_file deploy/asset-inventory-cloudformation/elastic-agent-ec2.yml \
    "cloudformation-asset-inventory-single-account" \
    "${version}"
upload_file deploy/asset-inventory-cloudformation/elastic-agent-ec2-organization.yml \
    "cloudformation-asset-inventory-organization-account" \
    "${version}"
upload_file deploy/asset-inventory-cloudformation/elastic-agent-direct-access-key.yml \
    "cloudformation-asset-inventory-direct-access-key-single-account" \
    "${version}"
upload_file deploy/asset-inventory-cloudformation/elastic-agent-direct-access-key-organization.yml \
    "cloudformation-asset-inventory-direct-access-key-organization-account" \
    "${version}"
upload_file deploy/asset-inventory-cloudformation/cloud-connectors-remote-role.yml \
    "cloudformation-asset-inventory-cloud-connectors-single-account" \
    "${version}"
upload_file deploy/asset-inventory-cloudformation/cloud-connectors-remote-role-organization.yml \
    "cloudformation-asset-inventory-cloud-connectors-organization-account" \
    "${version}"
upload_file deploy/cloudformation/cloud-connectors-guardduty.yml \
    "cloudformation-cloud-connectors-guardduty" \
    "${version}"
upload_file deploy/cloudformation/federated-identity-aws.yml \
    "cloudformation-federated-identity-aws" \
    "${version}"
upload_file deploy/cloudformation/federated-identity-wii-aws.yml \
    "cloudformation-federated-identity-wii-aws" \
    "${version}"
upload_file deploy/azure/ARM-for-cloud-connectors-wii.json \
    "arm-federated-identity-wii-azure" \
    "${version}"
