import type { Metadata } from "next";
import { Geist, Geist_Mono } from "next/font/google";
import "./globals.css";
import "katex/dist/katex.min.css";
import { withAuth } from "@workos-inc/authkit-nextjs";
import { Providers } from "@/app/providers";

const geistSans = Geist({
	variable: "--font-sans",
	subsets: ["latin"],
});

const geistMono = Geist_Mono({
	variable: "--font-mono",
	subsets: ["latin"],
});

export const metadata: Metadata = {
	title: "Lambda",
	description: "Chat with Lambda — ask about UI, React, Next.js, and coding.",
};

export default async function RootLayout({
	children,
}: Readonly<{
	children: React.ReactNode;
}>) {
	const { accessToken, ...initialAuth } = await withAuth();

	return (
		<html lang="en" suppressHydrationWarning>
			<body className={`${geistSans.variable} ${geistMono.variable} antialiased`}>
				<Providers initialAuth={initialAuth}>{children}</Providers>
			</body>
		</html>
	);
}
