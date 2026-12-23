import { defineConfig } from 'oxfmt';

export default defineConfig({
  singleQuote: true,
  sortImports: true,
  sortTailwindcss: {
    functions: ['clsx'],
  },
});
