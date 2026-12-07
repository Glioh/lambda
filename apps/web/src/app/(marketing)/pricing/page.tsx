import Image from "next/image";
import { Card, CardContent, CardDescription, CardHeader, CardTitle } from "@/components/ui/card";

const plans = [
	{
		name: "Free",
		price: "$0",
		allowance: "10 messages per 30 days",
	},
	{
		name: "Pro",
		// No checkout yet: WorkOS has no billing, and Lambda's own is still to come.
		price: null,
		allowance: "100 messages per 30 days",
	},
];

const Page = () => {
	return (
		<div className="flex flex-col max-w-3xl mx-auto w-full">
			<section className="space-y-6 pt-[16vh] 2xl:pt-48">
				<div className="flex flex-col items-center">
					<Image
						src="/logo.svg"
						alt="Lambda logo"
						width={50}
						height={50}
						className="hidden md:block"
					/>
				</div>
				<h1 className="text-xl md:text-3xl font-bold text-center">Pricing</h1>
				<p className="text-muted-foreground text-center text-sm md:text-base">
					Choose the plan that fits your needs.
				</p>
				<div className="grid gap-4 md:grid-cols-2">
					{plans.map(plan => (
						<Card key={plan.name} className="shadow-none">
							<CardHeader>
								<CardTitle>{plan.name}</CardTitle>
								<CardDescription>{plan.allowance}</CardDescription>
							</CardHeader>
							<CardContent>
								{plan.price ? (
									<p className="text-2xl font-semibold">{plan.price}</p>
								) : (
									<p className="text-2xl font-semibold text-muted-foreground">Coming soon</p>
								)}
							</CardContent>
						</Card>
					))}
				</div>
			</section>
		</div>
	);
};

export default Page;
