import { defineConfig } from '@hey-api/openapi-ts'

export default defineConfig({
  // The contract in the repository, not a URL: generating from a running
  // flow-api would make the client depend on which build happened to be up.
  input: '../../../api/openapi.yaml',
  // No `format` option. With none, openapi-ts runs no formatter, so what is
  // committed under src/api/generated/ is the generator's own emit and
  // regenerating is a no-op on any machine -- which is what lets CI's drift
  // check compare the committed files byte for byte. Setting
  // `format: 'prettier'` without the dependency formats nothing while still
  // printing "Running Prettier", and the check would then fail on whichever
  // machine does have prettier on its PATH.
  output: { path: './src/api/generated' },
  plugins: ['@hey-api/client-fetch'],
})
