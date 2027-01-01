import { QueryClient, QueryClientProvider } from "@tanstack/react-query";
import { RouterProvider } from "react-router-dom";
import { Toaster } from "sonner";
import { ApiError, setSessionExpiredHandler } from "./services/http";
import { router } from "./router";

const queryClient = new QueryClient({
  defaultOptions: {
    queries: {
      retry: (count, error) => count < 1 && !(error instanceof ApiError && error.status === 401),
      refetchOnWindowFocus: false
    }
  }
});

setSessionExpiredHandler(() => {
  queryClient.clear();
  if (window.location.pathname !== "/login") window.location.replace("/login");
});

export function App() {
  return (
    <QueryClientProvider client={queryClient}>
      <RouterProvider router={router} />
      <Toaster theme="system" position="top-right" toastOptions={{ style: { borderRadius: "1.125rem" } }} />
    </QueryClientProvider>
  );
}
