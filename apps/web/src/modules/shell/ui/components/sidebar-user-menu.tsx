"use client";

import Link from "next/link";
import { useAuth } from "@workos-inc/authkit-nextjs/components";
import { ChevronsUpDownIcon, CrownIcon, LogOutIcon, SunMoonIcon } from "lucide-react";
import { useTheme } from "next-themes";
import { Avatar, AvatarFallback, AvatarImage } from "@/components/ui/avatar";
import { DropdownMenu, DropdownMenuContent, DropdownMenuItem, DropdownMenuLabel, DropdownMenuPortal, DropdownMenuRadioGroup, DropdownMenuRadioItem, DropdownMenuSeparator, DropdownMenuSub, DropdownMenuSubContent, DropdownMenuSubTrigger, DropdownMenuTrigger, } from "@/components/ui/dropdown-menu";
import { SidebarMenu, SidebarMenuButton, SidebarMenuItem } from "@/components/ui/sidebar";
import { displayNameFor, initialsFor } from "@/lib/user-display";

/**
 * The sidebar footer account menu: plan upgrade, appearance, log out.
 * @returns {JSX.Element} The rendered account menu.
 */
export const SidebarUserMenu = () => {
	const { user, loading, signOut } = useAuth();
	const { theme, setTheme } = useTheme();

	const email = user?.email;
	const displayName = displayNameFor(user);

	return (
		<SidebarMenu>
			<SidebarMenuItem>
				<DropdownMenu>
					<DropdownMenuTrigger asChild>
						<SidebarMenuButton size="lg" className="data-[state=open]:bg-sidebar-accent">
							<Avatar className="size-7 rounded-md">
								<AvatarImage src={user?.profilePictureUrl ?? undefined} alt="" />
								<AvatarFallback className="rounded-md text-xs">{initialsFor(user)}</AvatarFallback>
							</Avatar>
							<div className="grid flex-1 text-left leading-tight">
								<span className="truncate text-sm font-medium">{loading ? "…" : displayName}</span>
								{/* Everyone is on the Free plan until the web reads the Plan from /api/usage. */}
								<span className="truncate text-xs text-muted-foreground">Free plan</span>
							</div>
							<ChevronsUpDownIcon className="ml-auto size-4" />
						</SidebarMenuButton>
					</DropdownMenuTrigger>

					<DropdownMenuContent
						side="top"
						align="start"
						sideOffset={8}
						className="w-(--radix-dropdown-menu-trigger-width) min-w-56"
					>
						{email && (
							<>
								<DropdownMenuLabel className="truncate text-xs font-normal text-muted-foreground">
									{email}
								</DropdownMenuLabel>
								<DropdownMenuSeparator />
							</>
						)}

						<DropdownMenuItem asChild>
							<Link href="/pricing">
								<CrownIcon />
								Upgrade plan
							</Link>
						</DropdownMenuItem>

						<DropdownMenuSub>
							<DropdownMenuSubTrigger className="gap-2">
								<SunMoonIcon className="size-4 text-muted-foreground" />
								<span>Appearance</span>
							</DropdownMenuSubTrigger>
							<DropdownMenuPortal>
								<DropdownMenuSubContent>
									<DropdownMenuRadioGroup value={theme} onValueChange={setTheme}>
										<DropdownMenuRadioItem value="light">Light</DropdownMenuRadioItem>
										<DropdownMenuRadioItem value="dark">Dark</DropdownMenuRadioItem>
										<DropdownMenuRadioItem value="system">System</DropdownMenuRadioItem>
									</DropdownMenuRadioGroup>
								</DropdownMenuSubContent>
							</DropdownMenuPortal>
						</DropdownMenuSub>

						<DropdownMenuSeparator />

						{/* Returns to the default Sign-out URI configured in the WorkOS dashboard. */}
						<DropdownMenuItem onSelect={() => void signOut()}>
							<LogOutIcon />
							Log out
						</DropdownMenuItem>
					</DropdownMenuContent>
				</DropdownMenu>
			</SidebarMenuItem>
		</SidebarMenu>
	);
};
