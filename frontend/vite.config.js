import { svelte } from '@sveltejs/vite-plugin-svelte';
import tailwindcss from '@tailwindcss/vite';
import { svelteTesting } from '@testing-library/svelte/vite';
import { visualizer } from 'rollup-plugin-visualizer';
import { defineConfig } from 'vite';
import { excalidrawAssetsPlugin } from './scripts/excalidraw-assets.js';

const enableBundleAnalyzer = process.env.ANALYZE === 'true';
const pluginProxies = {};
if (process.env.PLUGIN_DEV_PORTS) {
  for (const entry of process.env.PLUGIN_DEV_PORTS.split(',')) {
    const [name, port] = entry.split('=');
    if (name && port) {
      pluginProxies[`/api/plugins/${name}/assets`] = {
        target: `http://localhost:${port}`,
        changeOrigin: true,
        ws: true,
      };
    }
  }
}

export default defineConfig({
  base: './',
  plugins: [
    svelte(),
    svelteTesting(),
    tailwindcss(),
    excalidrawAssetsPlugin(),
    ...(enableBundleAnalyzer
      ? [
          visualizer({
            filename: 'dist/bundle-analyzer.html',
            open: false,
            gzipSize: true,
            brotliSize: true,
            template: 'treemap',
          }),
        ]
      : []),
  ],
  optimizeDeps: {
    entries: ['index.html'],
    include: [
      'react',
      'react-dom',
      'react-dom/client',
      'react/jsx-runtime',
      'react/jsx-dev-runtime',
      'debug',
      'extend',
      '@excalidraw/excalidraw',
      '@excalidraw/mermaid-to-excalidraw',
      '@milkdown/kit',
      '@milkdown/kit/component/image-block',
      '@milkdown/kit/core',
      '@milkdown/kit/plugin/clipboard',
      '@milkdown/kit/plugin/listener',
      '@milkdown/kit/plugin/upload',
      '@milkdown/kit/preset/commonmark',
      '@milkdown/kit/preset/gfm',
      '@milkdown/kit/prose/state',
      '@milkdown/kit/prose/view',
      '@milkdown/kit/utils',
      '@milkdown/utils',
      '@milkdown/theme-nord',
      '@xyflow/svelte',
      '@atlaskit/pragmatic-drag-and-drop/element/adapter',
      '@atlaskit/pragmatic-drag-and-drop-hitbox/closest-edge',
      '@atlaskit/pragmatic-drag-and-drop-hitbox/tree-item',
      '@atlaskit/pragmatic-drag-and-drop-auto-scroll/element',
      'marked',
      'mermaid',
      'shiki/core',
      'shiki/engine/javascript',
      'shiki/langs/bash.mjs',
      'shiki/langs/c.mjs',
      'shiki/langs/cpp.mjs',
      'shiki/langs/css.mjs',
      'shiki/langs/diff.mjs',
      'shiki/langs/go.mjs',
      'shiki/langs/html.mjs',
      'shiki/langs/java.mjs',
      'shiki/langs/javascript.mjs',
      'shiki/langs/json.mjs',
      'shiki/langs/jsx.mjs',
      'shiki/langs/markdown.mjs',
      'shiki/langs/php.mjs',
      'shiki/langs/python.mjs',
      'shiki/langs/ruby.mjs',
      'shiki/langs/rust.mjs',
      'shiki/langs/scss.mjs',
      'shiki/langs/shellscript.mjs',
      'shiki/langs/sql.mjs',
      'shiki/langs/svelte.mjs',
      'shiki/langs/toml.mjs',
      'shiki/langs/tsx.mjs',
      'shiki/langs/typescript.mjs',
      'shiki/langs/xml.mjs',
      'shiki/langs/yaml.mjs',
      'shiki/themes/github-dark.mjs',
      'shiki/themes/github-light.mjs',
    ],
    exclude: [
      '@tauri-apps/api',
      '@tauri-apps/api/path',
      '@tauri-apps/plugin-dialog',
      '@tauri-apps/plugin-fs',
      'tauri-pty',
      '@xterm/xterm',
      '@xterm/addon-fit',
      '@xterm/addon-webgl',
    ],
  },
  server: {
    port: 5555,
    warmup: {
      clientFiles: [
        'src/App.svelte',
        'src/lib/pages/MainApp.svelte',
        'src/lib/features/items/ItemDetail.svelte',
        'src/lib/workspaces/WorkspaceDetail.svelte',
        'src/lib/features/collections/CollectionBoard.svelte',
        'src/lib/features/collections/CollectionList.svelte',
        'src/lib/features/assets/AssetBrowser.svelte',
      ],
    },
    proxy: {
      ...pluginProxies,
      '/api': {
        target: 'http://localhost:7777',
        changeOrigin: true,
      },
    },
  },
  build: {
    sourcemap: false,
    outDir: 'dist',
    emptyOutDir: true,
    assetsDir: '_app',
    rolldownOptions: {
      output: {
        codeSplitting: {
          groups: [
            {
              name: 'dompurify',
              test: /node_modules\/dompurify\//,
              priority: 10,
              includeDependenciesRecursively: false,
            },
            {
              name: 'floating-ui',
              test: /@floating-ui\//,
              priority: 20,
            },
            {
              name: 'milkdown',
              test: /@milkdown/,
            },
            {
              name: 'dnd',
              test: /@atlaskit\/pragmatic-drag-and-drop/,
            },
            {
              name: 'xterm',
              test: /@xterm/,
            },
            {
              name: 'excalidraw',
              test: /@excalidraw\/(?!excalidraw\/dist\/(?:prod|dev)\/locales)/,
              includeDependenciesRecursively: false,
            },
            {
              name: 'mermaid',
              test: /node_modules\/mermaid\//,
              includeDependenciesRecursively: false,
            },
            {
              name: 'cytoscape',
              test: /node_modules\/cytoscape\//,
              includeDependenciesRecursively: false,
            },
          ],
        },
      },
    },
  },
});
