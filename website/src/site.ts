// Addresses and the install command, kept in one place so both pages agree.

const repo = 'https://github.com/danielgtmn/ownpanel';

export const links = {
  repo,
  wiki: `${repo}/wiki`,
  install: `${repo}/wiki/Installation`,
  security: `${repo}/wiki/Security`,
  roadmap: `${repo}/wiki/Roadmap`,
  releases: `${repo}/releases`,
  securityPolicy: `${repo}/security/policy`,
  issues: `${repo}/issues`,
  license: `${repo}/blob/main/LICENSE`,
};

// Exactly as README.md and wiki/Installation.md give it.
export const installCommand =
  'curl -fsSL https://raw.githubusercontent.com/danielgtmn/ownpanel/main/install.sh | sudo bash';

// The installer of the latest stable release, served by this site
// (public/install.sh, written by scripts/install-script.mjs).
export const siteInstallCommand = 'curl -fsSL https://ownpanel.dev/install.sh | sudo bash';
