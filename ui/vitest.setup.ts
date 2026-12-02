// jsdom implements no fetch, so Node's own Request is used, and it refuses
// the relative urls the generated client emits (the contract's
// `servers: [- url: /]`, same origin in the browser). Giving the client the
// jsdom document's origin reproduces what the browser does with them.
import { client } from './packages/flows-ui/src/api/generated/client.gen'

client.setConfig({ baseUrl: window.location.origin })
