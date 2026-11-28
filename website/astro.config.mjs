// The ownpanel.dev website. Fully static: no adapter and no server code, so
// any static host serves dist/, ownpanel itself included.
import { defineConfig } from 'astro/config';

export default defineConfig({
  site: 'https://ownpanel.dev',
  output: 'static',
  trailingSlash: 'ignore',
  build: { format: 'directory', inlineStylesheets: 'always' },
  // No telemetry from the site's own pages, and no prefetching scripts.
  prefetch: false,
  devToolbar: { enabled: false },
});
