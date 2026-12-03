# Test Postgres and Redis

Throwaway services on the homelab cluster for tests that need a real Postgres
(IMM-2039) or Redis (IMM-2040). Namespace `huddle-go-test`, reachable from the
LAN and from in-cluster CI through NodePorts on any node, for example
`192.168.77.10`.

| Service | Image | NodePort |
|---|---|---|
| Postgres (db `huddle_test`, user `huddle`) | `postgres:18.6-alpine` | 30543 |
| Redis (password required, no persistence) | `redis:8.10-alpine` | 30637 |

There are no persistent volumes. A pod restart wipes everything, so a test
creates what it needs (its own schema or key prefix) and never relies on data
left by an earlier run.

## Connecting from tests

Tests read three environment variables. A test that needs one of them and finds
it unset fails rather than skips, because a skipped check proves nothing.

**Agents must not run the command below.** It decodes a cluster Secret, and
reading Secrets is for humans only (IMM-2210). An agent, whether a Claude agent,
a local model or a reviewer, runs locally only the tests that need none of
these variables, and relies on Woodpecker CI, which has the credentials, for
the full suite. It does not `kubectl exec` into a pod to work around this either.
A human working locally sets the variables like this:

```sh
PW=$(kubectl get secret test-services -n huddle-go-test -o jsonpath='{.data.password}' | base64 -d)
export HUDDLE_TEST_DATABASE_URL="postgres://huddle:$PW@192.168.77.10:30543/huddle_test?sslmode=disable"
export HUDDLE_TEST_REDIS_ADDR=192.168.77.10:30637
export HUDDLE_TEST_REDIS_PASSWORD="$PW"
```

## Applying

```sh
kubectl apply -f namespace.yaml -f test-services-sealed.yaml -f postgres.yaml -f redis.yaml
```

The password lives only in the SealedSecret. To rotate it, reseal a new value
over `test-services-sealed.yaml` and restart both deployments.
