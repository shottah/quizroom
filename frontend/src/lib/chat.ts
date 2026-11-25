import { plural } from "../hooks";

/** The toast shown when a chat job finishes while the chat is closed. */
export function toastText(job: { status: string; added: number; kind?: string }, topicName: string): string {
  if (job.status === "failed") return "Claude couldn't finish. Open the chat to retry.";
  if (job.kind === "paper") return `Paper ready: ${plural(job.added, "question", "questions")}.`;
  if (job.kind === "debrief") return "Your debrief is ready.";
  if (job.kind === "setup" && job.added > 0) return "Exam set up.";
  if (job.added === 0) return "Claude replied.";
  const noun = topicName ? `${topicName} question` : "question";
  return `${plural(job.added, noun, `${noun}s`)} added.`;
}
