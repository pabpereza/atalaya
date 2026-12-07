// One lint configuration for the shared views and the web console.
module.exports = {
  root: true,
  parser: '@typescript-eslint/parser',
  parserOptions: { ecmaVersion: 2022, sourceType: 'module', ecmaFeatures: { jsx: true } },
  settings: { react: { version: '18.3' } },
  env: { browser: true, es2022: true },
  plugins: ['@typescript-eslint', 'react', 'react-hooks', 'jsx-a11y'],
  extends: [
    'eslint:recommended',
    'plugin:@typescript-eslint/recommended',
    'plugin:react/recommended',
    'plugin:react/jsx-runtime',
    'plugin:react-hooks/recommended',
    'plugin:jsx-a11y/recommended',
  ],
  rules: {
    'react/prop-types': 'off',
    '@typescript-eslint/no-unused-vars': ['error', { argsIgnorePattern: '^_' }],
    // The shared views must not depend on either shell.
    'no-restricted-imports': [
      'error',
      { patterns: ['@kinvolk/*', '@mui/*', 'react-router*', '@headlamp-k8s/*'] },
    ],
  },
  ignorePatterns: ['dist', 'node_modules'],
};
