import { apiFetch } from "./http";
import { HealthResponse, ReadyResponse } from "@/types/health";

export async function checkHealth(): Promise<HealthResponse> {
  const response = await apiFetch("/health");
  return response.json();
}

export async function checkReady(): Promise<ReadyResponse> {
  const response = await apiFetch("/ready");
  return response.json();
}
