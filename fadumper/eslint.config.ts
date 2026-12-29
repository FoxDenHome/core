import js from '@eslint/js';
import { defineConfig } from 'eslint/config';
import { flatConfigs as importX } from 'eslint-plugin-import-x';
import eslintPrettierRecommended from 'eslint-plugin-prettier/recommended';
import unicorn from 'eslint-plugin-unicorn';
import { configs as tseslint } from 'typescript-eslint';

export default defineConfig(
  { ignores: ['dist', 'downloads'] },
  js.configs.all,
  tseslint.all,
  importX.recommended,
  importX.typescript,
  eslintPrettierRecommended,
  unicorn.configs.all,
  {
    languageOptions: {
      ecmaVersion: 2025,
      sourceType: 'module',

      parserOptions: { project: ['./tsconfig.json', './ui/tsconfig.json', './tsconfig.eslint.json'] },
    },

    settings: {
      'import-x/resolver': { typescript: true, node: true },
    },

    rules: {
      'arrow-body-style': 'off',
      camelcase: 'off',
      'class-methods-use-this': 'off',
      'max-len': ['error', 200],
      'eol-last': 'off',
      eqeqeq: ['error', 'always'],
      'linebreak-style': 'off',
      'no-underscore-dangle': 'off',

      'no-restricted-imports': [
        'error',
        {
          paths: [
            {
              name: 'lodash',
              message: 'Only submodule imports are permitted.',
            },
            {
              name: 'react-redux',
              message: 'Only import the hooks from store.ts to avoid store poisoning',
            },
          ],
        },
      ],

      'no-inline-comments': [
        'error',
        {
          ignorePattern: 'webpack.*?:\\s.+',
        },
      ],

      'sort-imports': [
        'error',
        {
          ignoreCase: true,
          ignoreDeclarationSort: true,
        },
      ],

      'sort-keys': 'off',
      'no-warning-comments': 'off',
      'func-style': 'off',
      'no-ternary': 'off',
      'id-length': 'off',
      'default-case': 'off',
      'consistent-return': 'off',
      'max-lines-per-function': ['error', 250],
      complexity: ['error', 20],
      'no-undefined': 'off',
      'no-plusplus': 'off',
      'no-param-reassign': 'off',
      'no-continue': 'off',
      'max-statements': ['error', 150],
      'max-lines': ['error', 1000],
      'max-classes-per-file': ['error', 10],
      'max-params': 'off',
      'init-declarations': 'off',
      'require-unicode-regexp': 'off',
      'prefer-named-capture-group': 'off',

      'no-void': [
        'error',
        {
          allowAsStatement: true,
        },
      ],

      'spaced-comment': [
        'error',
        'always',
        {
          markers: ['/'],
        },
      ],

      'capitalized-comments': 'off',
      'object-curly-newline': 'off',
      'one-var-declaration-per-line': 'error',

      'no-implicit-coercion': [
        2,
        {
          allow: ['!!'],
        },
      ],

      'one-var': ['error', 'never'],
      'padded-blocks': 'off',
      'prefer-arrow-callback': 'error',
      'prefer-const': 'error',
      'prefer-destructuring': 'error',
      'import-x/export': 'error',
      'import-x/no-default-export': 'error',

      'import-x/extensions': [
        'error',
        {
          pattern: {
            scss: 'always',
            otf: 'always',
            js: 'always',
          },
        },
      ],

      'import-x/no-duplicates': 'error',
      'import-x/no-dynamic-require': 'error',
      'import-x/no-extraneous-dependencies': 'error',
      'import-x/no-unresolved': 'error',

      'import-x/no-unused-modules': [
        'error',
        {
          unusedExports: true,
        },
      ],

      'import-x/order': [
        'error',
        {
          alphabetize: {
            order: 'asc',
          },

          'newlines-between': 'never',
        },
      ],

      'prettier/prettier': 'error',

      'no-else-return': [
        'error',
        {
          allowElseIf: false,
        },
      ],

      '@typescript-eslint/naming-convention': 'off',
      '@typescript-eslint/no-type-alias': 'off',
      '@typescript-eslint/no-parameter-properties': 'off',
      '@typescript-eslint/strict-boolean-expressions': 'off',
      '@typescript-eslint/lines-between-class-members': 'off',
      '@typescript-eslint/prefer-enum-initializers': 'off',

      '@typescript-eslint/max-params': [
        'error',
        {
          max: 6,
        },
      ],

      '@typescript-eslint/prefer-readonly-parameter-types': [
        'off',
        {
          ignoreInferredTypes: true,
        },
      ],

      '@typescript-eslint/explicit-function-return-type': 'off',
      '@typescript-eslint/no-magic-numbers': 'off',
      '@typescript-eslint/consistent-type-imports': 'off',
      '@typescript-eslint/sort-type-constituents': 'error',
      '@typescript-eslint/no-non-null-assertion': 'error',
      '@typescript-eslint/init-declarations': 'off',
      '@typescript-eslint/no-use-before-define': 'off',
      '@typescript-eslint/method-signature-style': 'off',

      '@typescript-eslint/ban-ts-comment': [
        'error',
        {
          'ts-expect-error': true,
          'ts-ignore': true,
          'ts-nocheck': true,
          'ts-check': true,
        },
      ],

      '@typescript-eslint/member-ordering': 'error',

      '@typescript-eslint/no-shadow': [
        'error',
        {
          ignoreTypeValueShadow: true,
        },
      ],

      '@typescript-eslint/no-explicit-any': [
        'error',
        {
          ignoreRestArgs: true,
        },
      ],

      '@typescript-eslint/explicit-module-boundary-types': 'error',

      '@typescript-eslint/no-unnecessary-condition': [
        'error',
        {
          allowConstantLoopConditions: true,
        },
      ],

      '@typescript-eslint/no-unsafe-assignment': 'error',
      '@typescript-eslint/no-unsafe-call': 'error',
      '@typescript-eslint/no-unsafe-member-access': 'error',
      '@typescript-eslint/no-unsafe-return': 'error',
      '@typescript-eslint/no-unnecessary-type-assertion': 'error',
      '@typescript-eslint/restrict-template-expressions': 'error',
      '@typescript-eslint/no-unsafe-argument': 'error',
      '@typescript-eslint/restrict-plus-operands': 'error',

      '@typescript-eslint/parameter-properties': [
        'error',
        {
          prefer: 'parameter-property',
        },
      ],

      '@typescript-eslint/use-unknown-in-catch-callback-variable': 'off',
      // Contradicts import-x/no-unused-modules, which rejects exports nothing imports
      '@typescript-eslint/require-types-exports': 'off',
      'unicorn/prevent-abbreviations': 'off',
      'unicorn/no-await-expression-member': 'off',
      'unicorn/filename-case': 'off',
      'unicorn/number-literal-case': 'off',
      'unicorn/explicit-length-check': 'off',
      'unicorn/no-array-callback-reference': 'off',
      'unicorn/prefer-query-selector': 'off',
      'unicorn/no-array-reduce': 'off',
      'unicorn/prefer-spread': 'off',
      'unicorn/no-useless-undefined': 'off',
      'unicorn/no-new-array': 'off',
      'unicorn/no-document-cookie': 'error',
      'unicorn/no-null': 'off',
      'unicorn/custom-error-definition': 'error',
      'unicorn/switch-case-braces': 'off',
      'unicorn/no-keyword-prefix': 'off',
      'unicorn/no-process-exit': 'off',
      'unicorn/try-complexity': [
        'error',
        {
          max: 10,
        },
      ],

      'unicorn/name-replacements': 'off',
      'unicorn/no-top-level-assignment-in-function': 'off',
      'unicorn/consistent-boolean-name': 'off',
      'unicorn/prefer-temporal': 'off',
      'unicorn/consistent-class-member-order': 'off',
    },
  },
  {
    // ESLint loads its config from the default export
    files: ['eslint.config.ts'],
    rules: {
      'import-x/no-default-export': 'off',
      'import-x/no-unused-modules': 'off',
    },
  },
  {
    // The search UI in the browser reports through alert() and the console
    files: ['ui/src/**/*.ts'],
    rules: {
      'no-alert': 'off',
      'no-console': 'off',
    },
  },
);
