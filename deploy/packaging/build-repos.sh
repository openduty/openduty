#!/usr/bin/env bash
# Turns a directory of openduty-agent .deb and .rpm files into a signed apt repository and a signed yum/dnf
# repository, as static files you can put on any web server (the release workflow publishes them to GitHub Pages).
#
#   GPG_KEY=<fingerprint> [GNUPGHOME=...] [REPO_URL=https://...] deploy/packaging/build-repos.sh <packages-dir> <out-dir>
#
# Needs: gpg, apt-ftparchive (apt-utils), createrepo_c (createrepo-c), rpmsign (rpm). The private key must be usable
# without a prompt (a CI secret imported into a temporary keyring). What is signed:
#   apt  InRelease and Release.gpg (the repository metadata, which lists the hash of every package)
#   yum  every .rpm, and repodata/repomd.xml (repomd.xml.asc)
# and the public key is written next to them, in both forms.
set -euo pipefail
pkgs=$(realpath "${1:?packages dir}"); out=${2:?out dir}
: "${GPG_KEY:?set GPG_KEY to the signing key fingerprint}"
REPO_URL=${REPO_URL:-https://openduty.github.io/openduty}
mkdir -p "$out"; out=$(realpath "$out")
gpgq() { gpg --batch --yes --pinentry-mode loopback --passphrase "${GPG_PASSPHRASE:-}" --default-key "$GPG_KEY" "$@"; }

# ---- apt ----
apt="$out/apt"; rm -rf "$apt"
for deb in "$pkgs"/*.deb; do
 name=$(basename "$deb"); name=${name%%_*}
 mkdir -p "$apt/pool/main/o/$name"
 cp "$deb" "$apt/pool/main/o/$name/"
done
archs=()
for a in amd64 arm64; do
	ls "$apt"/pool/main/o/*/*_"$a".deb >/dev/null 2>&1 && archs+=("$a")
done
[ ${#archs[@]} -gt 0 ] || { echo "no .deb files in $pkgs" >&2; exit 1; }
(
	cd "$apt"
	for a in "${archs[@]}"; do
		mkdir -p "dists/stable/main/binary-$a"
		apt-ftparchive --arch "$a" packages pool >"dists/stable/main/binary-$a/Packages"
		gzip -9kf "dists/stable/main/binary-$a/Packages"
	done
	apt-ftparchive \
		-o APT::FTPArchive::Release::Origin=OpenDuty -o APT::FTPArchive::Release::Label=OpenDuty \
		-o APT::FTPArchive::Release::Suite=stable -o APT::FTPArchive::Release::Codename=stable \
		-o APT::FTPArchive::Release::Architectures="${archs[*]}" -o APT::FTPArchive::Release::Components=main \
		release dists/stable >dists/stable/Release
	gpgq --clearsign -o dists/stable/InRelease dists/stable/Release
	gpgq --armor --detach-sign -o dists/stable/Release.gpg dists/stable/Release
)

# ---- yum / dnf ----
rpm="$out/rpm"; rm -rf "$rpm"
for pair in x86_64:x86_64 aarch64:aarch64; do
	arch=${pair%%:*}
	ls "$pkgs"/*."$arch".rpm >/dev/null 2>&1 || continue
	mkdir -p "$rpm/$arch"
	cp "$pkgs"/*."$arch".rpm "$rpm/$arch/"
	rpmsign --define "__gpg $(command -v gpg)" --define "_gpg_name $GPG_KEY" --define "_gpg_path ${GNUPGHOME:-$HOME/.gnupg}" \
		--define "__gpg_sign_cmd %{__gpg} gpg --batch --no-verbose --no-armor --pinentry-mode loopback --passphrase '${GPG_PASSPHRASE:-}' --no-secmem-warning -u \"%{_gpg_name}\" -sbo %{__signature_filename} --digest-algo sha256 %{__plaintext_filename}" \
		--addsign "$rpm/$arch"/*.rpm >/dev/null
	createrepo_c -q "$rpm/$arch"
	gpgq --armor --detach-sign -o "$rpm/$arch/repodata/repomd.xml.asc" "$rpm/$arch/repodata/repomd.xml"
done
[ -d "$rpm" ] || { echo "no .rpm files in $pkgs" >&2; exit 1; }

# ---- keys and client configuration ----
gpg --batch --yes --armor --export "$GPG_KEY" >"$out/openduty.gpg.asc"
gpg --batch --yes --export "$GPG_KEY" >"$out/openduty-archive-keyring.gpg"
cat >"$out/openduty-agent.repo" <<REPO
[openduty]
name=OpenDuty
baseurl=$REPO_URL/rpm/\$basearch
enabled=1
gpgcheck=1
repo_gpgcheck=1
gpgkey=$REPO_URL/openduty.gpg.asc
REPO
fpr=$(gpg --batch --with-colons --fingerprint "$GPG_KEY" | awk -F: '/^fpr:/ {print $10; exit}')
printf '%s\n' "$fpr" >"$out/FINGERPRINT"
echo "apt and rpm repositories written to $out (key fingerprint $fpr)"
