import { Alert, AlertDescription, AlertTitle } from "@/components/ui/alert";
import { AlertCircle } from "lucide-react";

interface ErrorPanelProps {
  error: Error | string | null;
  title?: string;
}

export function ErrorPanel({ error, title = "出错了" }: ErrorPanelProps) {
  if (!error) return null;

  return (
    <Alert variant="destructive">
      <AlertCircle className="size-4" />
      <AlertTitle>{title}</AlertTitle>
      <AlertDescription>{typeof error === "string" ? error : error.message}</AlertDescription>
    </Alert>
  );
}
