import { RawAgentOutput, fetchRunArtifact } from "../api/client";

export function parseRawOutputContent(raw: string): RawAgentOutput | null {
  try {
    const parsed = JSON.parse(raw) as Partial<RawAgentOutput>;
    if (
      parsed &&
      typeof parsed === "object" &&
      (typeof parsed.stdout === "string" ||
        typeof parsed.stderr === "string" ||
        typeof parsed.exit_code === "number" ||
        typeof parsed.step_name === "string")
    ) {
      return {
        step_name: typeof parsed.step_name === "string" ? parsed.step_name : "",
        harness: typeof parsed.harness === "string" ? parsed.harness : undefined,
        model: typeof parsed.model === "string" ? parsed.model : undefined,
        exit_code: typeof parsed.exit_code === "number" ? parsed.exit_code : 0,
        timed_out: Boolean(parsed.timed_out),
        duration_ms:
          typeof parsed.duration_ms === "number" ? parsed.duration_ms : undefined,
        stdout: typeof parsed.stdout === "string" ? parsed.stdout : "",
        stderr: typeof parsed.stderr === "string" ? parsed.stderr : "",
        parsed_text:
          typeof parsed.parsed_text === "string" ? parsed.parsed_text : undefined,
        error: typeof parsed.error === "string" ? parsed.error : undefined,
      };
    }
    return null;
  } catch {
    return null;
  }
}

export async function downloadArtifactAuthenticated(
  runId: string,
  artifactId: string,
  filename: string
): Promise<void> {
  const text = await fetchRunArtifact(runId, artifactId);
  const blob = new Blob([text], { type: "application/json;charset=utf-8" });
  const objectUrl = URL.createObjectURL(blob);
  try {
    const anchor = document.createElement("a");
    anchor.href = objectUrl;
    anchor.download = filename;
    anchor.style.display = "none";
    document.body.appendChild(anchor);
    anchor.click();
    document.body.removeChild(anchor);
  } finally {
    URL.revokeObjectURL(objectUrl);
  }
}
