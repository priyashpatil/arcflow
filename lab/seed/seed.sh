#!/bin/sh
# Registers the lab's VictoriaMetrics as an ArcFlow datasource through the
# API, as the machine user arcflow-admin, unless one by that name exists.
# Prints how to call the API by hand; `seed.sh token` prints just a token.
set -eu -o pipefail
. /lab/seed.env

ARCFLOW=http://localhost:8000/api/v1alpha1
SCOPE="openid urn:zitadel:iam:org:project:id:$ZITADEL_PROJECT:aud urn:zitadel:iam:org:projects:roles"

TOKEN=$(curl -sSf -u "$CLIENT_ID:$CLIENT_SECRET" http://localhost:8080/oauth/v2/token \
  -d grant_type=client_credentials --data-urlencode "scope=$SCOPE" | jq -r .access_token)
if [ "${1:-}" = token ]; then
  echo "$TOKEN"
  exit 0
fi

EXISTING=$(curl -sSf -H "Authorization: Bearer $TOKEN" "$ARCFLOW/datasources")
if echo "$EXISTING" | jq -e '.items[] | select(.name == "lab")' >/dev/null; then
  echo "The lab datasource is already registered"
else
  echo "Registering the lab datasource"
  curl -sSf -H "Authorization: Bearer $TOKEN" -H 'Content-Type: application/json' "$ARCFLOW/datasources" \
    -d '{"name":"lab","kind":"victoriametrics","url":"http://victoriametrics:8428","poll_interval_seconds":10}' |
    jq -c '{id, name, url}'
fi

cat <<EOF
ArcFlow: http://localhost:8000 (users viewer, editor, admin; password Password1!)
API token for curl, valid 12 hours:
  TOKEN=\$(docker compose -f lab/compose.yaml run --rm -T seed token)
  curl -H "Authorization: Bearer \$TOKEN" http://localhost:8000/api/v1alpha1/topology?format=text
EOF
