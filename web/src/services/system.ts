import { apiFetch, apiGet, apiPost, apiPut, ApiError, endSession, request } from "./http";

export const getSystemVersion = () => apiGet<{ version: string }>("/api/system/version");

export const changePassword = (body: { current_password: string; new_password: string }) => apiPut<void>("/api/system/password", body).then(endSession);

export const exportSystemData = async () => {
  const response = await apiFetch("/api/system/export");
  if (!response.ok) throw new ApiError("export failed", response.status, await response.text());
  return response.blob();
};

export interface ImportValidationResult {
  valid: boolean;
  files: string[];
  errors: string[];
}

export const importSystemData = async (file: File): Promise<ImportValidationResult> => {
  const formData = new FormData();
  formData.append("file", file);
  return request<ImportValidationResult>("/api/system/import", { method: "POST", body: formData });
};

export const confirmImport = () => apiPost<void>("/api/system/import/confirm");
