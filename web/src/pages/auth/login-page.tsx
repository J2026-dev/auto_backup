import { AuthForm, type AuthPageProps } from "./auth-form";

export function LoginPage({ onComplete }: AuthPageProps) {
  return <AuthForm setup={false} onComplete={onComplete} />;
}
