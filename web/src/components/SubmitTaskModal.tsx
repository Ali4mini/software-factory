import { FormEvent, useState } from "react";
import { Plus, X } from "lucide-react";
import { APIError, SubmitResponse, submitTask } from "../api/client";

export interface SubmitTaskModalProps {
  open: boolean;
  onClose: () => void;
  onSubmitted: (res: SubmitResponse) => void;
}

export function SubmitTaskModal({
  open,
  onClose,
  onSubmitted,
}: SubmitTaskModalProps) {
  const [title, setTitle] = useState("");
  const [body, setBody] = useState("");
  const [labelsInput, setLabelsInput] = useState("");
  const [submitting, setSubmitting] = useState(false);
  const [error, setError] = useState<string | null>(null);

  if (!open) {
    return null;
  }

  const handleSubmit = async (e: FormEvent) => {
    e.preventDefault();
    const cleanTitle = title.trim();
    if (!cleanTitle) {
      setError("Task title is required.");
      return;
    }

    setSubmitting(true);
    setError(null);
    const labels = labelsInput
      .split(",")
      .map((s) => s.trim())
      .filter((s) => s.length > 0);

    try {
      const res = await submitTask({
        title: cleanTitle,
        body: body.trim(),
        ...(labels.length > 0 ? { labels } : {}),
      });
      setTitle("");
      setBody("");
      setLabelsInput("");
      onSubmitted(res);
      onClose();
    } catch (err) {
      setError(
        err instanceof APIError ? err.message : "Failed to submit task"
      );
    } finally {
      setSubmitting(false);
    }
  };

  return (
    <div
      role="dialog"
      aria-modal="true"
      aria-labelledby="submit-task-title"
      className="fixed inset-0 z-50 flex items-center justify-center bg-[#0A0A0B]/80 p-4 backdrop-blur-xs"
      onClick={(e) => {
        if (e.target === e.currentTarget) {
          onClose();
        }
      }}
    >
      <div className="w-full max-w-lg rounded-xl border border-[#3F3F46] bg-[#18181B] p-6 shadow-[0_16px_32px_-8px_rgba(0,0,0,0.75)]">
        <div className="flex items-start justify-between gap-3 border-b border-[#26262A] pb-4">
          <div>
            <h2
              id="submit-task-title"
              className="text-base font-semibold tracking-tight text-[#EDEDED]"
            >
              Submit New Task
            </h2>
            <p className="mt-1 text-xs text-[#A1A1AA]">
              Creates a GitHub issue with the factory trigger label and enqueues
              an autonomous pipeline run.
            </p>
          </div>
          <button
            type="button"
            onClick={onClose}
            aria-label="Close submit task modal"
            className="rounded-md p-1 text-[#71717A] transition-colors hover:bg-[#26262A] hover:text-[#EDEDED]"
          >
            <X className="h-4 w-4" />
          </button>
        </div>

        {error && (
          <div className="mt-4 rounded-lg border border-[#F87171]/35 bg-[#F87171]/10 px-3 py-2 text-xs text-[#F87171]">
            {error}
          </div>
        )}

        <form onSubmit={(e) => void handleSubmit(e)} className="mt-4 space-y-4">
          <div>
            <label
              htmlFor="submit-task-title-input"
              className="block text-xs font-medium text-[#A1A1AA]"
            >
              Title
            </label>
            <input
              id="submit-task-title-input"
              type="text"
              autoFocus
              value={title}
              onChange={(e) => setTitle(e.target.value)}
              placeholder="e.g. Add rate limiting middleware to /api/v1/submit"
              className="mt-1.5 w-full rounded-lg border border-[#26262A] bg-[#0E0E10] px-3 py-2 text-sm text-[#EDEDED] placeholder:text-[#52525B] focus:border-[#B4F224] focus:outline-none"
            />
          </div>

          <div>
            <label
              htmlFor="submit-task-body-input"
              className="block text-xs font-medium text-[#A1A1AA]"
            >
              Specification / Context
            </label>
            <textarea
              id="submit-task-body-input"
              rows={4}
              value={body}
              onChange={(e) => setBody(e.target.value)}
              placeholder="Acceptance criteria, relevant files, or edge cases..."
              className="mt-1.5 w-full rounded-lg border border-[#26262A] bg-[#0E0E10] px-3 py-2 font-mono text-xs leading-relaxed text-[#EDEDED] placeholder:text-[#52525B] focus:border-[#B4F224] focus:outline-none"
            />
          </div>

          <div>
            <label
              htmlFor="submit-task-labels-input"
              className="block text-xs font-medium text-[#A1A1AA]"
            >
              Additional Labels (comma-separated, optional)
            </label>
            <input
              id="submit-task-labels-input"
              type="text"
              value={labelsInput}
              onChange={(e) => setLabelsInput(e.target.value)}
              placeholder="e.g. backend, security"
              className="mt-1.5 w-full rounded-lg border border-[#26262A] bg-[#0E0E10] px-3 py-2 font-mono text-xs text-[#EDEDED] placeholder:text-[#52525B] focus:border-[#B4F224] focus:outline-none"
            />
          </div>

          <div className="flex items-center justify-end gap-2 border-t border-[#26262A] pt-4">
            <button
              type="button"
              onClick={onClose}
              className="rounded-lg border border-[#26262A] bg-[#131316] px-3.5 py-2 text-xs font-medium text-[#A1A1AA] transition-colors hover:border-[#3F3F46] hover:text-[#EDEDED]"
            >
              Cancel
            </button>
            <button
              type="submit"
              disabled={submitting}
              className="inline-flex items-center gap-1.5 rounded-lg bg-[#B4F224] px-4 py-2 text-xs font-semibold text-[#0A0A0B] transition-colors hover:bg-[#c6fa47] disabled:cursor-not-allowed disabled:opacity-50"
            >
              <Plus className="h-3.5 w-3.5" />
              <span>{submitting ? "Submitting..." : "Submit Task"}</span>
            </button>
          </div>
        </form>
      </div>
    </div>
  );
}
