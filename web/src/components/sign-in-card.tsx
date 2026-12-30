"use client";

import { LogIn } from "lucide-react";
import { cn } from "@/lib/utils";

import { Button } from "@/components/ui/button";

// Adapted from shadcnblocks Passkey 1 (free block): a simple sign-in card
// that links to the Pocket ID login route. No passkey ceremony happens here.
interface SignInCardProps {
  heading?: string;
  description?: string;
  button?: { text: string; url: string };
  className?: string;
}

const defaultProps: SignInCardProps = {
  heading: "Sign in",
  description: "Use your Pocket ID account to sign in to Company Brain.",
  button: { text: "Sign in with Pocket ID", url: "/auth/login" },
};

const SignInCard = ({ heading, description, button, className }: SignInCardProps) => {
  const h = heading ?? defaultProps.heading;
  const d = description ?? defaultProps.description;
  const b = button ?? defaultProps.button;
  return (
    <section className={cn("h-svh max-h-[1200px] min-h-[600px] w-full bg-muted", className)}>
      <div className="flex h-full items-center justify-center px-6">
        <div className="flex w-full flex-col items-center gap-6">
          <div className="flex w-full max-w-sm flex-col items-center gap-5 rounded-lg border bg-background p-6 shadow-xs">
            <div className="flex size-12 items-center justify-center rounded-full bg-muted">
              <LogIn className="size-6" />
            </div>
            <div className="flex flex-col gap-2 text-center">
              <h1 className="text-xl font-semibold">{h}</h1>
              <p className="text-sm text-muted-foreground">{d}</p>
            </div>
            <a href={b.url} className="w-full">
              <Button className="w-full">{b.text}</Button>
            </a>
          </div>
        </div>
      </div>
    </section>
  );
};

export { SignInCard };
