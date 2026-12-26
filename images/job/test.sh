#!/bin/bash
# Runs in a job container, as the user of the runner, and uses each tool that jobs may expect there.
set -euo pipefail
cd "$(mktemp -d)"

git --version
docker buildx version
docker compose version
gh --version
[ "$(echo '{"works": true}' | jq .works)" = true ]
[ "$(sudo --non-interactive id --user)" = 0 ]
ldconfig -p | grep --quiet libatomic.so.1
curl --silent --show-error --fail --location --output unzip-test.zip https://github.com/actions/checkout/archive/refs/tags/v7.0.1.zip
unzip -q unzip-test.zip
# As actions/cache packs and unpacks. If this program is missing, it uses gzip and does not say so.
tar --create --use-compress-program zstdmt --file cache.tzst checkout-7.0.1
mkdir unpacked
tar --extract --use-compress-program unzstd --file cache.tzst --directory unpacked
diff --recursive checkout-7.0.1 unpacked/checkout-7.0.1

node --version
npm install --global --no-fund --no-audit --loglevel error playwright@1.66.1
# The browser itself is a part of the job. Here only what it finds in the system counts, first by its libraries and then by a picture.
playwright install chromium > /dev/null
find ~/.cache/ms-playwright -type f \( -name chrome -o -name chrome-headless-shell -o -name headless_shell \) | tee browsers
[ -s browsers ]
while read -r browser; do
  if ldd "$browser" | grep "not found"; then exit 1; fi
done < browsers
playwright screenshot --browser chromium 'data:text/html,<h1>It works</h1>' page.png
file=$(head --bytes 4 page.png | tail --bytes 3)
[ "$file" = PNG ]
echo "all tools of the job work"
