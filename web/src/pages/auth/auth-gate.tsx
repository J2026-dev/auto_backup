import { useQuery } from "@tanstack/react-query";
import { Navigate, useLocation } from "react-router-dom";
import { LoaderCircle } from "lucide-react";
import { Button } from "@/components/ui/button";
import { AppLayout } from "@/layouts/app-layout";
import { checkAuth } from "@/services/auth";
import { AuthPanel } from "./auth-form";
import { LoginPage } from "./login-page";
import { SetupPage } from "./setup-page";

export function AuthGate() {
  const { pathname } = useLocation();
  const { data, isPending, isError, isFetching, refetch } = useQuery({
    queryKey: ["auth-check"],
    queryFn: checkAuth,
  });

  if (isPending) {
    return (
      <AuthPanel>
        <div role="status" className="flex items-center justify-center gap-3 text-sm text-muted-foreground">
          <LoaderCircle className="size-5 text-primary motion-safe:animate-spin" />正在检查登录状态…
        </div>
      </AuthPanel>
    );
  }

  if (isError || typeof data?.initialized !== "boolean" || (data.authenticated && !data.user)) {
    return (
      <AuthPanel>
        <h1 className="text-xl font-semibold">无法获取登录状态</h1>
        <p role="alert" className="mt-2 text-sm text-muted-foreground">请检查网络和服务状态后重试。</p>
        <Button className="mt-6 w-full" disabled={isFetching} onClick={() => void refetch()}>
          {isFetching ? "正在重试…" : "重试"}
        </Button>
      </AuthPanel>
    );
  }

  if (!data.initialized) return <SetupPage onComplete={() => refetch()} />;
  if (!data.authenticated || !data.user) return <LoginPage onComplete={() => refetch()} />;
  if (pathname === "/login" || pathname === "/setup") return <Navigate to="/" replace />;
  return <AppLayout user={data.user} />;
}
