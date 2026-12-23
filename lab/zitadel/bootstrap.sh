#!/bin/sh
# Sets up the lab's Zitadel for ArcFlow: a project with the viewer, editor,
# and admin roles, an SPA application, one user per role, and a machine user
# for scripts. Writes ArcFlow's OIDC settings to /lab/arcflow.env and the
# machine user's credentials to /lab/seed.env. Runs once; a rerun with
# /lab/arcflow.env present does nothing. Reaches Zitadel at its issuer URL.
set -eu -o pipefail

ZITADEL=http://localhost:8080
PAT_FILE=/zitadel/bootstrap/admin.pat
PASSWORD='Password1!'
WEB_ORIGINS='"http://localhost:8000/","http://localhost:5173/"'

if [ -s /lab/arcflow.env ]; then
  echo "Zitadel is already set up for ArcFlow"
  exit 0
fi

PAT=$(cat "$PAT_FILE")

# api METHOD PATH [BODY]: calls Zitadel and prints the JSON response.
api() {
  out=$(curl -sS -X "$1" "$ZITADEL$2" -H "Authorization: Bearer $PAT" \
    -H 'Content-Type: application/json' -H 'Connect-Protocol-Version: 1' \
    ${3:+-d "$3"} -w '\n%{http_code}')
  code=$(echo "$out" | tail -n1)
  body=$(echo "$out" | sed '$d')
  case $code in
    2*) echo "$body" ;;
    *) echo "Zitadel answered $code to $1 $2: $body" >&2; exit 1 ;;
  esac
}

echo "Reading the organization"
ORG=$(api GET /management/v1/orgs/me | jq -r .org.id)

echo "Creating the arcflow project and its roles"
PROJECT=$(api POST /zitadel.project.v2.ProjectService/CreateProject \
  "{\"organizationId\":\"$ORG\",\"name\":\"arcflow\",\"projectRoleAssertion\":true}" | jq -r .projectId)
for role in viewer editor admin; do
  api POST /zitadel.project.v2.ProjectService/AddProjectRole \
    "{\"projectId\":\"$PROJECT\",\"roleKey\":\"$role\",\"displayName\":\"$role\"}" >/dev/null
done

echo "Creating the web application"
CLIENT=$(api POST /zitadel.application.v2.ApplicationService/CreateApplication "{
  \"projectId\":\"$PROJECT\",\"name\":\"arcflow-web\",\"oidcConfiguration\":{
    \"redirectUris\":[$WEB_ORIGINS],\"postLogoutRedirectUris\":[$WEB_ORIGINS],
    \"responseTypes\":[\"OIDC_RESPONSE_TYPE_CODE\"],
    \"grantTypes\":[\"OIDC_GRANT_TYPE_AUTHORIZATION_CODE\",\"OIDC_GRANT_TYPE_REFRESH_TOKEN\"],
    \"applicationType\":\"OIDC_APP_TYPE_USER_AGENT\",\"authMethodType\":\"OIDC_AUTH_METHOD_TYPE_NONE\",
    \"version\":\"OIDC_VERSION_1_0\",\"developmentMode\":true,\"accessTokenType\":\"OIDC_TOKEN_TYPE_JWT\",
    \"accessTokenRoleAssertion\":true,\"idTokenRoleAssertion\":true,\"idTokenUserinfoAssertion\":true}}" | jq -r .oidcConfiguration.clientId)

grant() { # grant USER_ID ROLE
  api POST /zitadel.authorization.v2.AuthorizationService/CreateAuthorization \
    "{\"userId\":\"$1\",\"projectId\":\"$PROJECT\",\"organizationId\":\"$ORG\",\"roleKeys\":[\"$2\"]}" >/dev/null
}

for role in viewer editor admin; do
  echo "Creating the user $role"
  id=$(api POST /v2/users/new "{\"organizationId\":\"$ORG\",\"username\":\"$role\",\"human\":{
    \"profile\":{\"givenName\":\"Lab\",\"familyName\":\"$role\"},
    \"email\":{\"email\":\"$role@arcflow.lab\",\"isVerified\":true},
    \"password\":{\"password\":\"$PASSWORD\",\"changeRequired\":false}}}" | jq -r .id)
  grant "$id" "$role"
done

echo "Creating the machine user arcflow-admin"
id=$(api POST /v2/users/new "{\"organizationId\":\"$ORG\",\"username\":\"arcflow-admin\",
  \"machine\":{\"name\":\"arcflow-admin\",\"accessTokenType\":\"ACCESS_TOKEN_TYPE_JWT\"}}" | jq -r .id)
grant "$id" admin
SECRET=$(api POST "/v2/users/$id/secret" '{}' | jq -r .clientSecret)

cat >/lab/seed.env <<EOF
ZITADEL_PROJECT=$PROJECT
CLIENT_ID=arcflow-admin
CLIENT_SECRET=$SECRET
EOF
cat >/lab/arcflow.env <<EOF
ARCFLOW_OIDC_ISSUER=$ZITADEL
ARCFLOW_OIDC_AUDIENCE=$PROJECT
ARCFLOW_OIDC_CLIENT_ID=$CLIENT
ARCFLOW_OIDC_ROLE_CLAIM=urn:zitadel:iam:org:project:$PROJECT:roles
EOF
echo "Zitadel is set up: project $PROJECT, web client $CLIENT, users viewer, editor, and admin"
