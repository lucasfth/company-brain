"use client";

import { Fingerprint, LoaderIcon } from "lucide-react";
import { useState } from "react";
import { cn } from "@/lib/utils";

import { Button } from "@/components/ui/button";

interface Button {
  text: string;
  url: string;
  icon?: React.ReactNode;
}
interface Logo {
  src: string;
  alt: string;
  srcDark?: string;
  className?: string;
}

interface PasskeyFormProps {
  logo?: Logo & { url?: string };
  heading: string;
  description: string;
  button: Button;
  fallbackLink?: Button;
  successMessage: string;
  submittingLabel: string;
  className?: string;
}

interface Passkey1Props extends PasskeyFormProps {
  onSubmit?: () => Promise<void>;
}
type Props = Partial<Passkey1Props>;

const defaultProps: Passkey1Props = {
  logo: {
    src: "https://cdn.shadcnblocks.com/shadcnblocks/block/logos/shadcnblockscom-wordmark.svg",
    alt: "shadcnblocks",
    url: "https://www.shadcnblocks.com",
  },
  heading: "Continue with a passkey",
  description:
    "Use Face ID, Touch ID, or your hardware key. Nothing is typed and nothing is stored as a password.",
  button: {
    text: "Use passkey",
    url: "#",
  },
  fallbackLink: {
    text: "Sign in with password",
    url: "#",
  },
  successMessage: "Passkey verified. You're signed in.",
  submittingLabel: "Waiting for passkey…",
};

const Passkey1 = (props: Props) => {
  const {
    logo,
    heading,
    description,
    button,
    fallbackLink,
    successMessage,
    submittingLabel,
    className,
    onSubmit,
  } = {
    ...defaultProps,
    ...props,
  };

  const [isSubmitting, setIsSubmitting] = useState(false);
  const [isSubmitted, setIsSubmitted] = useState(false);
  const [error, setError] = useState<string | null>(null);

  const handlePasskey = async () => {
    try {
      setError(null);
      setIsSubmitting(true);
      if (onSubmit) {
        await onSubmit();
      } else {
        await new Promise((resolve) => setTimeout(resolve, 1000));
      }
      setIsSubmitted(true);
    } catch {
      setError("Passkey verification failed. Please try again.");
    } finally {
      setIsSubmitting(false);
    }
  };

  return (
    <section
      className={cn(
        "h-svh max-h-[1200px] min-h-[600px] w-full bg-muted",
        className,
      )}
    >
      <div className="flex h-full items-center justify-center px-6">
        <div className="flex w-full max-w-sm flex-col items-center gap-6">
          {logo && (
            <a href={logo.url ?? "#"}>
              <img src={logo.src} alt={logo.alt} className="h-8 dark:invert" />
            </a>
          )}
          <div className="flex w-full flex-col items-center gap-5 rounded-lg border bg-background p-6 shadow-xs">
            <div className="flex size-12 items-center justify-center rounded-full bg-muted">
              <Fingerprint className="size-6" />
            </div>
            <div className="flex flex-col gap-2 text-center">
              <h1 className="text-xl font-semibold">{heading}</h1>
              <p className="text-sm text-muted-foreground">{description}</p>
            </div>
            {isSubmitted ? (
              <div
                role="status"
                aria-live="polite"
                className="w-full rounded-lg bg-muted px-4 py-3 text-center text-sm font-medium"
              >
                {successMessage}
              </div>
            ) : (
              <>
                {error && <p className="text-sm text-destructive">{error}</p>}
                <Button
                  type="button"
                  className="w-full"
                  disabled={isSubmitting}
                  onClick={handlePasskey}
                >
                  {isSubmitting ? (
                    <LoaderIcon className="size-4 animate-spin" aria-hidden />
                  ) : null}
                  {isSubmitting ? submittingLabel : button.text}
                </Button>
              </>
            )}
          </div>
          {fallbackLink && (
            <a
              href={fallbackLink.url}
              className="text-sm font-medium text-primary hover:underline"
            >
              {fallbackLink.text}
            </a>
          )}
        </div>
      </div>
    </section>
  );
};

export { Passkey1 };
