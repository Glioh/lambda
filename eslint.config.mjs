import nextCoreWebVitals from "eslint-config-next/core-web-vitals";
import nextTypescript from "eslint-config-next/typescript";

const files = ["apps/web/**/*.{js,jsx,mjs,ts,tsx,mts,cts}"];
const scope = config => (config.ignores ? config : { ...config, files });
export default [
	...nextCoreWebVitals.map(scope),
	...nextTypescript.map(scope),
	{ files, rules: { "@typescript-eslint/no-unused-vars": ["warn", { ignoreRestSiblings: true }] } },
	{
		ignores: ["**/node_modules/**", "**/.next/**", "**/out/**", "**/build/**", "**/next-env.d.ts"],
	},
];
