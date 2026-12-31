import { AuthForm, type AuthPageProps } from "./auth-form";

export function SetupPage({ onComplete }: AuthPageProps) {
  return <AuthForm setup onComplete={onComplete} />;
}
