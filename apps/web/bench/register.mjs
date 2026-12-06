// Benchmark-only preload: lets the chat route's server modules load outside Next.js.
// `server-only` throws unless resolved with the `react-server` condition, but that
// condition also swaps in React's server build, which breaks the auth SDK's imports.
// Resolve just `server-only` to its no-op server entry instead.

import { registerHooks } from "node:module";

registerHooks({
	resolve(specifier, context, nextResolve) {
		if (specifier === "server-only") {
			const resolved = nextResolve(specifier, { ...context, conditions: ["react-server"] });
			return { ...resolved, shortCircuit: true };
		}
		return nextResolve(specifier, context);
	},
});
