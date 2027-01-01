// Lets `node --test` import the console's own .tsx/.ts modules: resolves the "@/" alias,
// compiles TSX with the repo's TypeScript, and turns stylesheet imports into empty modules.
import { register } from "node:module"
register("./loader.mjs", import.meta.url)
