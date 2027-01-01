import { existsSync, readFileSync } from "node:fs"
import { dirname, resolve as pathResolve } from "node:path"
import { fileURLToPath, pathToFileURL } from "node:url"
import ts from "typescript"

const root = pathResolve(dirname(fileURLToPath(import.meta.url)), "..")
const EXT = ["", ".ts", ".tsx", "/index.ts", "/index.tsx"]

export async function resolve(specifier, context, next) {
  if (specifier.startsWith("@/")) {
    const base = pathResolve(root, specifier.slice(2))
    const hit = EXT.map((e) => base + e).find((p) => existsSync(p) && /\.tsx?$/.test(p))
    if (hit) return { url: pathToFileURL(hit).href, shortCircuit: true }
  }
  return next(specifier, context)
}

export async function load(url, context, next) {
  if (url.endsWith(".json") && !url.includes("/node_modules/")) return { format: "json", source: readFileSync(fileURLToPath(url), "utf8"), shortCircuit: true }
  if (url.endsWith(".css")) return { format: "module", source: "export default {}", shortCircuit: true }
  if (/\.tsx?$/.test(url) && !url.includes("/node_modules/")) {
    const source = readFileSync(fileURLToPath(url), "utf8")
    const out = ts.transpileModule(source, {
      compilerOptions: { module: ts.ModuleKind.ESNext, target: ts.ScriptTarget.ES2022, jsx: ts.JsxEmit.ReactJSX },
      fileName: fileURLToPath(url),
    })
    return { format: "module", source: out.outputText, shortCircuit: true }
  }
  return next(url, context)
}
