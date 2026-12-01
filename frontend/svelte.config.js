import { preprocessMeltUI, sequence } from '@melt-ui/pp';
import { vitePreprocess } from '@sveltejs/vite-plugin-svelte';

const meltMarkerRegex = /\buse:melt\b|\bmelt\s*=\s*\{|@melt-ui/;

function fastMeltGuard(melt) {
  return {
    name: 'melt-ui-fast-guard',
    async markup(input) {
      if (!meltMarkerRegex.test(input.content)) {
        return null;
      }
      return melt.markup(input);
    },
  };
}

export default {
  preprocess: sequence([vitePreprocess(), fastMeltGuard(preprocessMeltUI())]),
};
