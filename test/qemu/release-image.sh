#!/usr/bin/env bash
# Downloads a release's image for new USB sticks, checks that the release
# workflow signed it, and prints where it is. A run of the harness with
# -usb-older starts a server from it.
#
#   test/qemu/release-image.sh TAG DIR
#
# TAG is the release's, or that of its images made again since, such as
# v1.2.3+20261222. It needs cosign, and gh signed in to GitHub.
set -euo pipefail

if [ $# -ne 2 ]; then
	echo "usage: release-image.sh TAG DIR" >&2
	exit 2
fi
tag=$1
dir=$2
repository=${GITHUB_REPOSITORY:-vilanobeachflorida/racksail}

# The images are made again on main, and a release's own at its tag.
case $tag in
*+*) ref=refs/heads/main ;;
*) ref=refs/tags/$tag ;;
esac

mkdir -p "$dir"
gh release download "$tag" --repo "$repository" --dir "$dir" \
	--pattern '*-amd64-usb.img.xz' --pattern '*-amd64-usb.img.xz.sigstore.json' >&2
images=("$dir"/*-amd64-usb.img.xz)
if [ ${#images[@]} -ne 1 ] || [ ! -f "${images[0]}" ]; then
	echo "release-image.sh: $dir has no image of $tag, or others too: ${images[*]}" >&2
	exit 1
fi
cosign verify-blob --bundle "${images[0]}.sigstore.json" \
	--certificate-identity "https://github.com/$repository/.github/workflows/release.yml@$ref" \
	--certificate-oidc-issuer https://token.actions.githubusercontent.com "${images[0]}" >&2
echo "${images[0]}"
