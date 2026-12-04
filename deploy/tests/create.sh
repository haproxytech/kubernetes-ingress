#!/bin/sh
set -e
clustername=${1:-dev}
dockerfile=${CUSTOMDOCKERFILE:-build/Dockerfile}
DIR=$(dirname "$0")
# `task tools-install` installs the pinned kind under /<TMP>/kind/<version>/,
# the same layout the CI runner uses. Fall back to PATH only when absent.
KIND_VERSION=$(sed -n 's/^ *KIND_VERSION: *//p' "$DIR/../../taskfile/.tools.yml" 2>/dev/null)
KIND_BIN=${KIND_BIN:-/"${TMP:-tmp}"/kind/$KIND_VERSION/kind}
if ! command -v "$KIND_BIN" >/dev/null 2>&1; then
  command -v kind >/dev/null 2>&1 || { echo >&2 "Kind not installed.  Aborting."; exit 1; }
  KIND_BIN=kind
  echo >&2 "using kind from PATH: $(command -v kind)"
fi
command -v kubectl >/dev/null 2>&1 || { echo >&2 "Kubectl not installed.  Aborting."; exit 1; }

printf %80s |tr " " "="; echo ""
if [ -n "${CI_ENV}" ]; then
  echo "cluster was already created by $CI_ENV CI"

  echo "building image for ingress controller"
  if [ -n "${GITLAB_CI}" ]; then
    echo "haproxytech/kubernetes-ingress image already available from previous stage"
  else
    docker build -t haproxytech/kubernetes-ingress -f build/Dockerfile .
  fi

  echo "loading image of ingress controller in kind"
  "$KIND_BIN" load docker-image haproxytech/kubernetes-ingress:latest  --name=$clustername
elif [ -n "${K8S_IC_STABLE}" ]; then
  "$KIND_BIN" delete cluster --name $clustername
  "$KIND_BIN" create cluster --name $clustername --config $DIR/kind-config.yaml

  echo "using last stable image for ingress controller"
  docker pull haproxytech/kubernetes-ingress:latest
  "$KIND_BIN" load docker-image haproxytech/kubernetes-ingress:latest  --name=$clustername
else
  "$KIND_BIN" delete cluster --name $clustername
  "$KIND_BIN" create cluster --name $clustername --config $DIR/kind-config.yaml

  echo "building image for ingress controller"
  docker build -t haproxytech/kubernetes-ingress -f "${dockerfile}" .

  echo "loading image of ingress controller in kind"
  "$KIND_BIN" load docker-image haproxytech/kubernetes-ingress:latest  --name=$clustername
fi

printf %80s |tr " " "="; echo ""
if [ -n "${GITLAB_CI}" ]; then
  echo "haproxytech/http-echo:latest pulled from CI registry"
  echo "haproxytech/proxy-protocol:latest pulled from CI registry"
else
  docker build --build-arg TARGETPLATFORM="linux/amd64" -t haproxytech/http-echo -f deploy/tests/images/http-echo/Dockerfile deploy/tests/images/http-echo
  docker build --build-arg TARGETPLATFORM="linux/amd64" -t haproxytech/proxy-protocol -f deploy/tests/images/proxy-protocol/Dockerfile deploy/tests/images/proxy-protocol
fi
echo "loading image http-echo in kind"
"$KIND_BIN" load docker-image haproxytech/http-echo:latest --name=$clustername
echo "loading image proxy-protocol in kind"
"$KIND_BIN" load docker-image haproxytech/proxy-protocol:latest --name=$clustername

printf %80s |tr " " "="; echo ""
echo "Create HAProxy namespace ..."
kubectl apply -f $DIR/config/0.namespace.yaml
printf %80s |tr " " "="; echo ""
echo "Install custom resource definitions ..."
kubectl apply -f $DIR/../../deploy/tests/config/crd/rbac.yaml
kubectl apply -f $DIR/../../deploy/tests/config/crd/job-crd.yaml
kubectl wait --for=condition=complete --timeout=60s job/haproxy-ingress-crd -n haproxy-controller

printf %80s |tr " " "="; echo ""
echo "deploying Ingress Controller ..."
kubectl apply -f $DIR/config/1.rbac.yaml
kubectl apply -f $DIR/config/2.configmap.yaml
kubectl apply -f $DIR/config/2.1.global.yaml
kubectl apply -f $DIR/config/2.2.ingressclass.yaml

kubectl apply -f $DIR/config/3.ingress-controller.yaml
kubectl apply -f $DIR//config/echo-app.yaml
printf %80s |tr " " "="; echo ""

echo "wait --for=condition=ready ..."
COUNTER=0
while [  $COUNTER -lt 150 ]; do
    sleep 2
    kubectl get pods -n haproxy-controller --no-headers --selector=run=haproxy-ingress | awk '{print "haproxy-controller/haproxy-kubernetes-ingress " $3 " " $5}'
    result=$(kubectl get pods -n haproxy-controller  --no-headers --selector=run=haproxy-ingress | awk '{print $3}')
    if [ "$result" = "Running" ]; then
      COUNTER=151
    else
      COUNTER=`expr $COUNTER + 1`
    fi
done

time kubectl wait --for=condition=ready --timeout=10m pod -l run=haproxy-ingress -n haproxy-controller
