import { defineConfig } from 'astro/config';

// https://astro.build/config
const site = process.env.DEPLOY_SITE || 'https://el-j.github.io/run-zero';
const base = process.env.DEPLOY_BASE || '/run-zero';

export default defineConfig({
  site,
  base,
  output: 'static',
  build: {
    format: 'directory',
    // The copy committed to docs/ (make website-build) lacks the git-ignored
    // _astro/ directory, so its pages carry their styles themselves.
    inlineStylesheets: process.env.INLINE_CSS ? 'always' : 'auto'
  }
});
