"use client";

import type { ComponentProps } from "react";
import { AuthKitProvider } from "@workos-inc/authkit-nextjs/components";
import { ThemeProvider } from "next-themes";
import { Toaster } from "sonner";
import { QueryProvider } from "@/app/(app)/query-provider";

interface Props {
	children: React.ReactNode;
	/** Server-resolved auth (without the access token), so the client needn't fetch it on mount. */
	initialAuth: ComponentProps<typeof AuthKitProvider>["initialAuth"];
}

export function Providers({ children, initialAuth }: Props) {
	return (
		<AuthKitProvider initialAuth={initialAuth}>
			<ThemeProvider attribute="class" defaultTheme="system" enableSystem disableTransitionOnChange>
				<QueryProvider>
					{children}
					<Toaster />
				</QueryProvider>
			</ThemeProvider>
		</AuthKitProvider>
	);
}
