"use client";

import { useAuth } from "@workos-inc/authkit-nextjs/components";
import { LogOutIcon } from "lucide-react";
import { Avatar, AvatarFallback, AvatarImage } from "@/components/ui/avatar";
import { Button } from "@/components/ui/button";
import { DropdownMenu, DropdownMenuContent, DropdownMenuItem, DropdownMenuLabel, DropdownMenuSeparator, DropdownMenuTrigger, } from "@/components/ui/dropdown-menu";
import { displayNameFor, initialsFor } from "@/lib/user-display";

interface Props {
	showName?: boolean;
}

/** Renders the signed-in user's avatar with an account menu. */
export const UserControl = ({ showName }: Props) => {
	const { user, signOut } = useAuth();

	if (!user) {
		return null;
	}

	const displayName = displayNameFor(user);

	return (
		<DropdownMenu>
			<DropdownMenuTrigger asChild>
				<Button variant="ghost" size={showName ? "sm" : "icon"} className="rounded-md px-1">
					<Avatar className="size-8 rounded-md">
						<AvatarImage src={user.profilePictureUrl ?? undefined} alt="" />
						<AvatarFallback className="rounded-md text-xs">{initialsFor(user)}</AvatarFallback>
					</Avatar>
					{showName && <span className="text-sm font-medium">{displayName}</span>}
					<span className="sr-only">Open account menu</span>
				</Button>
			</DropdownMenuTrigger>
			<DropdownMenuContent align="end" className="min-w-56">
				<DropdownMenuLabel className="grid leading-tight">
					<span className="truncate text-sm font-medium">{displayName}</span>
					<span className="truncate text-xs font-normal text-muted-foreground">{user.email}</span>
				</DropdownMenuLabel>
				<DropdownMenuSeparator />
				{/* Returns to the default Sign-out URI configured in the WorkOS dashboard. */}
				<DropdownMenuItem onSelect={() => void signOut()}>
					<LogOutIcon />
					Log out
				</DropdownMenuItem>
			</DropdownMenuContent>
		</DropdownMenu>
	);
};
