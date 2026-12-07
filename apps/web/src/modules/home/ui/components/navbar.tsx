"use client";

import Link from "next/link";
import Image from "next/image";
import { useAuth } from "@workos-inc/authkit-nextjs/components";
import { Button } from "@/components/ui/button";
import { UserControl } from "@/components/user-control";
import { useScroll } from "@/hooks/use-scroll";
import { cn } from "@/lib/utils";

/** Renders responsive marketing navigation and account controls. */
export const Navbar = () => {
	const isScrolled = useScroll();
	const { user, loading } = useAuth();

	return (
		<nav
			className={cn(
				"p-4 bg-transparent fixed top-0 left-0 right-0 z-50 transition-all duration-200",
				"border-b border-transparent",
				isScrolled && "bg-background border-border",
			)}
		>
			<div className="max-w-5xl mx-auto w-full flex justify-between items-center">
				<Link href="/" className="flex items-center gap-2">
					<Image src="/logo.svg" alt="Lambda Logo" width={24} height={24} />
					<span className="font-semibold text-lg">Lambda</span>
				</Link>
				{!loading && !user && (
					<div className="flex gap-2">
						{/* Plain links, not <Link>: prefetching would start a sign-in flow. */}
						<Button asChild variant="outline" size="sm">
							<a href="/sign-up">Sign Up</a>
						</Button>
						<Button asChild size="sm">
							<a href="/sign-in">Sign In</a>
						</Button>
					</div>
				)}
				{user && <UserControl showName />}
			</div>
		</nav>
	);
};
