#!/usr/bin/env bash
set -e

# Change to project root
cd "$(dirname "$0")/../../.."
PROJECT_ROOT=$(pwd)

# Wait for server to start if it's not running
echo "Checking if server is running..."
if ! curl -s http://localhost:8080 > /dev/null; then
  echo "Server is not running. Please start the server first."
  exit 1
fi

PROXY_URL="${PROXY_URL:-http://localhost:8080/registries/mynpm/repositories/npm-proxy/}"
LOCAL_URL="${LOCAL_URL:-http://localhost:8080/registries/mynpm/repositories/npm-local/}"
VIRTUAL_URL="${VIRTUAL_URL:-http://localhost:8080/registries/mynpm/repositories/npm-virtual/}"

echo "Publishing dummy package..."
cd tests/integration/npm/dummy-pkg
npm version patch
npm publish --registry="$LOCAL_URL"

echo "Publishing scoped package..."
cd ../scoped-pkg
npm version patch
npm publish --registry="$LOCAL_URL"

echo "Installing real package from proxy..."
mkdir -p ../workspace && cd ../workspace
rm -rf node_modules package.json package-lock.json
npm init -y

# Third-party packages are pinned and never run install scripts, because the test
# only needs to download them.
SCOPED_PKG="@babel/helper-validator-identifier@8.1.8"

# We will test npm install using the proxy
npm install --ignore-scripts is-odd@3.0.1 "$SCOPED_PKG" --registry="$PROXY_URL"

echo "Installing dummy packages from local..."
npm install --ignore-scripts my-dummy-pkg @valisgo-test/scoped-pkg --registry="$LOCAL_URL"

echo "Installing packages from virtual..."
mkdir -p ../virtual-workspace && cd ../virtual-workspace
rm -rf node_modules package.json package-lock.json
npm init -y
npm install --ignore-scripts is-number@7.0.0 my-dummy-pkg "$SCOPED_PKG" @valisgo-test/scoped-pkg --registry="$VIRTUAL_URL"

echo "Integration test completed successfully!"
