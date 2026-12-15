import path from "node:path";
import type { NextConfig } from "next";

const nextConfig: NextConfig = {
	transpilePackages: ["@lambda/api-client"],
	output: process.env.CONTAINER_BUILD === "1" ? "standalone" : undefined,
	outputFileTracingRoot: path.resolve(process.cwd(), "../.."),
};

export default nextConfig;
