#!/usr/bin/env bash
# Deploys ARM-for-cloud-connectors-wii.json from a private blob URL with the Elastic values in its query string,
# the same shape as the portal "Deploy to Azure" link, and checks the outputs, the role assignment and the error messages.
# Needs az logged in with Owner on the subscription. Deletes what it creates.
# Usage: test-arm-wii.sh [subscription ID, default: the current az subscription]
set -euo pipefail

template=$(dirname "$0")/ARM-for-cloud-connectors-wii.json
subscription=${1:-$(az account show --query id -o tsv)}
location=westeurope
suffix=$(openssl rand -hex 4)
rg=rg-test-arm-wii-$suffix
sa=starmwii$suffix
org=1234567890
rid=abc123def456

az account set -s "$subscription"
# Subscription role assignments and subscription deployments stay after the resource group is deleted.
cleanup() {
    local identities principal id
    identities=$(az identity list -g "$rg" --query '[].{p: principalId, c: tags."elastic-cloud-connector-id"}' -o json 2>/dev/null || echo '[]')
    for principal in $(jq -r '.[].p' <<<"$identities"); do
        for id in $(az role assignment list --scope "/subscriptions/$subscription" --query "[?principalId=='$principal'].id" -o tsv); do
            az role assignment delete --ids "$id" -o none && echo "cleanup: deleted role assignment of $principal"
        done
    done
    for id in $(jq -r '.[].c' <<<"$identities"); do
        az deployment sub delete -n "ElasticCloudRoleAssignment-$id" --no-wait && echo "cleanup: deleting deployment ElasticCloudRoleAssignment-$id"
    done
    az group delete -n "$rg" --yes --no-wait
}
trap cleanup EXIT
az group create -n "$rg" -l "$location" --tags purpose=test-arm-wii -o none
az storage account create -g "$rg" -n "$sa" -l "$location" --sku Standard_LRS --allow-blob-public-access false --min-tls-version TLS1_2 -o none
key=$(az storage account keys list -g "$rg" -n "$sa" --query '[0].value' -o tsv)
az storage container create --account-name "$sa" --account-key "$key" -n templates -o none
az storage blob upload --account-name "$sa" --account-key "$key" -c templates -n wii.json -f "$template" --overwrite -o none --only-show-errors
sas=$(az storage blob generate-sas --account-name "$sa" --account-key "$key" -c templates -n wii.json --permissions r --https-only \
    --expiry "$(date -u -v+2H +%Y-%m-%dT%H:%MZ 2>/dev/null || date -u -d +2hours +%Y-%m-%dT%H:%MZ)" -o tsv)
blob="https://$sa.blob.core.windows.net/templates/wii.json?$sas"

failures=0
fail() {
    echo "FAIL: $*"
    failures=$((failures + 1))
}
expect_eq() { [[ "$2" == "$3" ]] || fail "$1: expected '$3', got '$2'"; }

query() { # environment resourceType provider region
    echo "elasticOrganizationId=$org&elasticCloudProvider=$3&elasticCloudRegion=$4&elasticCloudEnvironment=$1&elasticResourceType=$2&elasticResourceId=$rid"
}

deploy_ok() { # name query expected-issuer expected-subject
    local out
    # az returns the output names in camelCase
    out=$(az deployment group create -g "$rg" -n "$1" --template-uri "$blob&$2" --query properties.outputs -o json) || {
        fail "$1: deployment failed"
        return
    }
    expect_eq "$1 Issuer" "$(jq -r .issuer.value <<<"$out")" "$3"
    expect_eq "$1 Subject" "$(jq -r .subject.value <<<"$out")" "$4"
    [[ -n "$(jq -r ".clientId.value // empty" <<<"$out")" ]] || fail "$1: ClientId output is empty"
    [[ -n "$(jq -r ".tenantId.value // empty" <<<"$out")" ]] || fail "$1: TenantId output is empty"
    expect_eq "$1 SubscriptionId" "$(jq -r .subscriptionId.value <<<"$out")" "$subscription"
    echo "$1: Issuer=$(jq -r .issuer.value <<<"$out") Subject=$(jq -r .subject.value <<<"$out")"
    last_connector_id=$(jq -r .elasticCloudConnectorId.value <<<"$out")
    last_role_assignment_id=$(jq -r .roleAssignmentId.value <<<"$out")
}

expect_monitoring_reader() { # label connector-id
    local principal roles
    principal=$(az identity show -g "$rg" -n "ElasticCloudIdentity-$2" --query principalId -o tsv)
    roles=$(az role assignment list --assignee-object-id "$principal" --scope "/subscriptions/$subscription" \
        --query "[?scope=='/subscriptions/$subscription'].roleDefinitionName" -o json | jq -c .)
    expect_eq "$1 subscription role assignments" "$roles" '["Monitoring Reader"]'
    expect_eq "$1 RoleAssignmentId output" "$last_role_assignment_id" \
        "$(az role assignment list --assignee-object-id "$principal" --scope "/subscriptions/$subscription" --query "[0].id" -o tsv)"
    echo "$1: principalId=$principal roles=$roles"
}

deploy_fails() { # name expected-message-fragment az-template-args...
    local name=$1 want=$2 err
    shift 2
    if err=$(az deployment group create -g "$rg" -n "$name" "$@" -o none 2>&1); then
        fail "$name: deployment succeeded, expected an error with '$want'"
        return
    fi
    if [[ "$err" == *"$want"* ]]; then
        echo "$name: failed with: $(grep -o "The template variable '[^']*'" <<<"$err" | head -1)"
    else
        fail "$name: error does not contain '$want': $err"
    fi
}

deploy_ok prod-deployment "$(query production deployment gcp europe-west1)" \
    "https://workload-identity-issuer.us-east-1.aws.svc.elastic.cloud/orgs/$org" "deployment:$rid"
deploy_ok prod-project "$(query production project gcp europe-west1)" \
    "https://workload-identity-issuer.europe-west1.gcp.svc.elastic.cloud/orgs/$org" "project:$rid"

fic=$(az identity federated-credential list -g "$rg" --identity-name "ElasticCloudIdentity-$last_connector_id" -o json)
expect_eq "prod-project credential issuer" "$(jq -r '.[0].issuer' <<<"$fic")" "https://workload-identity-issuer.europe-west1.gcp.svc.elastic.cloud/orgs/$org"
expect_eq "prod-project credential subject" "$(jq -r '.[0].subject' <<<"$fic")" "project:$rid"
expect_eq "prod-project credential audience" "$(jq -r '.[0].audiences | join(",")' <<<"$fic")" "api://AzureADTokenExchange"
expect_eq "prod-project credential count" "$(jq length <<<"$fic")" "1"

expect_monitoring_reader prod-project "$last_connector_id"
first_connector_id=$last_connector_id
# The portal gives each run a new deployment name, so a second run of the same link must reuse the identity.
deploy_ok prod-project-again "$(query production project gcp europe-west1)" \
    "https://workload-identity-issuer.europe-west1.gcp.svc.elastic.cloud/orgs/$org" "project:$rid"
expect_eq "prod-project-again connector id" "$last_connector_id" "$first_connector_id"
expect_monitoring_reader prod-project-again "$last_connector_id"
expect_eq "prod-project-again identity count" "$(az identity list -g "$rg" --query 'length([])' -o tsv)" "2"

deploy_ok qa-deployment "$(query qa deployment azure eastus2)" \
    "https://workload-identity-issuer.eastus2.azure.svc.qa.elastic.cloud/orgs/$org" "deployment:$rid"

deploy_fails no-template-link "Open this template from the Deploy to Azure link in Kibana" --template-file "$template"
deploy_fails missing-resource-id "has no value for elasticResourceId" \
    --template-uri "$blob&elasticOrganizationId=$org&elasticCloudProvider=aws&elasticCloudRegion=us-east-1&elasticCloudEnvironment=production&elasticResourceType=deployment"
deploy_fails environment-not-allowed "elasticCloudEnvironment must be one of production, qa, staging" \
    --template-uri "$blob&$(query prod deployment aws us-east-1)"
deploy_fails region-not-filled "elasticCloudRegion must contain only" \
    --template-uri "$blob&$(query production project aws CLOUD_REGION)"
deploy_fails region-with-host "elasticCloudRegion must contain only" \
    --template-uri "$blob&$(query production project aws evil.example%23)"

[[ $failures -eq 0 ]] || {
    echo "$failures check(s) failed"
    exit 1
}
echo "ok"
