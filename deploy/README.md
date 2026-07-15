# Deploying to Kubernetes

Everything the pipeline needs to run in a cluster: one multi-target
`Dockerfile` for the three Go services (the apiserver image also bakes in the
built React frontend), and manifests under `k8s/`.

## Build the images

From the **repository root** (the Dockerfile expects it as build context):

```sh
docker build -f deploy/Dockerfile --target whserver  -t cicd/whserver:latest  .
docker build -f deploy/Dockerfile --target worker    -t cicd/worker:latest    .
docker build -f deploy/Dockerfile --target apiserver -t cicd/apiserver:latest .
```

For a local cluster, load them in directly (no registry needed):

```sh
kind load docker-image cicd/whserver:latest cicd/worker:latest cicd/apiserver:latest
# or: minikube image load cicd/...
```

For a real cluster, push to a registry and update the `image:` fields (and drop
`imagePullPolicy: IfNotPresent` in favour of pinned tags).

## Configure and apply

```sh
cp deploy/k8s/secrets.example.yaml deploy/k8s/secrets.yaml   # gitignored
$EDITOR deploy/k8s/secrets.yaml                              # fill in real values
kubectl apply -k deploy/k8s
kubectl -n cicd get pods
```

What comes up:

| Workload    | Kind                    | Notes                                              |
|-------------|-------------------------|----------------------------------------------------|
| `postgres`  | StatefulSet + 1Gi PVC   | single replica; swap for a managed DB in real life |
| `whserver`  | Deployment + Service    | GitHub push → queued run                            |
| `worker`    | Deployment (+ dind)     | claims queued runs, executes jobs                   |
| `apiserver` | Deployment + Service    | read API + the React UI, one origin                 |

## Reaching it

Exposure is cluster-specific, so the manifests stop at ClusterIP Services:

```sh
kubectl -n cicd port-forward svc/apiserver 8081:8081   # UI + API → http://localhost:8081
kubectl -n cicd port-forward svc/whserver 8080:8080    # webhook (pair with a tunnel for GitHub)
```

For GitHub to actually deliver webhooks the whserver needs a public URL — an
Ingress/LoadBalancer on a real cluster, or a tunnel (e.g. `ngrok http 8080`)
against a local one.

## The dind tradeoff (read before scaling)

The engine drives the **Docker Engine API**, so each worker pod carries a
`docker:dind` sidecar as its private daemon. dind requires
`privileged: true` — a real security cost, contained to the worker pod and
documented rather than hidden. It is also the piece that makes "run jobs *as*
Kubernetes pods" the natural next evolution: swap the engine's translation
layer from Docker calls to pod specs and the sidecar (and its privilege)
disappears, while the job spec and everything upstream stay untouched.

Workers scale horizontally with no extra coordination —
`kubectl -n cicd scale deploy/worker --replicas=3` — because run claiming is
`FOR UPDATE SKIP LOCKED` in Postgres.
