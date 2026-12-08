import type { NextConfig } from "next";

const nextConfig: NextConfig = {
	transpilePackages: ["@lambda/api-client"],
	async rewrites() {
		const apiUrl = process.env.API_URL ?? "http://localhost:4000";
		return [
			{ source: "/api/chats/:path*", destination: `${apiUrl}/api/chats/:path*` },
			{ source: "/api/attachments/:path*", destination: `${apiUrl}/api/attachments/:path*` },
			{
				source: "/api/projects/:path*",
				destination: `${apiUrl}/api/projects/:path*`,
			},
			{
				source: "/api/usage",
				destination: `${apiUrl}/api/usage`,
			},
		];
	},
};

export default nextConfig;
