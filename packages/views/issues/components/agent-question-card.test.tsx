import { afterEach, beforeEach, describe, expect, it, vi } from "vitest";
import { cleanup, fireEvent, screen, waitFor } from "@testing-library/react";
import { QueryClient, QueryClientProvider } from "@tanstack/react-query";
import type { TimelineEntry } from "@multica/core/types";
import { issueKeys } from "@multica/core/issues/queries";
import { renderWithI18n } from "../../test/i18n";

const mutateAsync = vi.fn();
let isPending = false;

vi.mock("@multica/core/issues/mutations", async (importOriginal) => {
  const actual = await importOriginal<typeof import("@multica/core/issues/mutations")>();
  return {
    ...actual,
    useAnswerCommentQuestion: () => ({ mutateAsync, isPending }),
  };
});
vi.mock("@multica/core/api", async (importOriginal) => {
  const actual = await importOriginal<typeof import("@multica/core/api")>();
  return {
    ...actual,
    api: { ...actual.api, createTaskSupplement: vi.fn(), answerNativeQuestion: vi.fn() },
  };
});
vi.mock("@multica/core/hooks", async (importOriginal) => {
  const actual = await importOriginal<typeof import("@multica/core/hooks")>();
  return { ...actual, useWorkspaceId: () => "workspace" };
});
vi.mock("@multica/core/workspace/hooks", async (importOriginal) => {
  const actual = await importOriginal<typeof import("@multica/core/workspace/hooks")>();
  return { ...actual, useActorName: () => ({ getActorName: () => "Elon" }) };
});
vi.mock("../../common/actor-avatar", () => ({ ActorAvatar: () => null }));
const toastWarning = vi.fn();
vi.mock("sonner", () => ({ toast: { warning: (...args: unknown[]) => toastWarning(...args), error: vi.fn() } }));
vi.mock("../../editor", () => ({
  ReadonlyContent: ({ content }: { content: string }) => (
    <div data-testid="markdown"><span data-testid="plan-detail">{content}</span></div>
  ),
}));

import { api } from "@multica/core/api";
import { useAskDraftStore } from "@multica/core/issues/stores/ask-draft-store";
import type { AgentAnswerDraft, AgentQuestion } from "@multica/core/issues/agent-question";
import { AgentQuestionCard, CommentBodyContent, IssueQuestionHeaderChip } from "./agent-question-card";

const ISSUE = "issue-1";

function questionEntry(extra: Partial<TimelineEntry> = {}): TimelineEntry {
  return {
    type: "comment",
    id: "q-1",
    actor_type: "agent",
    actor_id: "agent-1",
    content: "markdown copy of the question",
    parent_id: "c-0",
    created_at: "2026-12-16T08:00:00Z",
    question: {
      text: "The filter decides how the export is built.",
      questions: [
        {
          id: "scope",
          type: "single",
          title: "Which orders should the export include?",
          options: [
            { id: "filtered", label: "Current filter", recommended: true },
            { id: "all", label: "All orders", description: "Built in the background" },
          ],
          allow_other: true,
        },
        {
          id: "fields",
          type: "multiple",
          title: "Which extra columns?",
          options: [
            { id: "items", label: "Items" },
            { id: "refund", label: "Refund status" },
          ],
          allow_other: false,
        },
      ],
    },
    ...extra,
  };
}

function renderEntry(entry: TimelineEntry, timeline: TimelineEntry[] = [entry]) {
  const qc = new QueryClient({ defaultOptions: { queries: { retry: false } } });
  qc.setQueryData(issueKeys.timeline(ISSUE), timeline);
  return renderWithI18n(
    <QueryClientProvider client={qc}>
      <CommentBodyContent issueId={ISSUE} entry={entry} />
    </QueryClientProvider>,
  );
}

describe("agent question card", () => {
  beforeEach(() => {
    mutateAsync.mockReset();
    mutateAsync.mockResolvedValue({});
    toastWarning.mockReset();
    isPending = false;
  });

  it("shows the agent's text and the card instead of the Markdown copy", () => {
    renderEntry(questionEntry());
    expect(screen.getByText("The filter decides how the export is built.")).toBeTruthy();
    expect(screen.queryByText("markdown copy of the question")).toBeNull();
    expect(screen.getAllByText("Which orders should the export include?").length).toBeGreaterThan(0);
    expect(screen.getByText("Recommended")).toBeTruthy();
  });

  it("walks every question and submits the whole card once", () => {
    renderEntry(questionEntry());
    const card = screen.getByTestId("agent-question-card");

    // Number keys pick options; Next stays disabled until the step is answered.
    const next = screen.getByRole("button", { name: "Next" }) as HTMLButtonElement;
    expect(next.disabled).toBe(true);
    fireEvent.keyDown(card, { key: "2" });
    expect(screen.getByRole("radio", { name: /All orders/ }).getAttribute("aria-checked")).toBe("true");
    fireEvent.click(next);

    expect(screen.getByText("Choose one or more.")).toBeTruthy();
    fireEvent.click(screen.getByRole("checkbox", { name: /Items/ }));
    fireEvent.click(screen.getByRole("checkbox", { name: /Refund status/ }));
    fireEvent.click(screen.getByRole("button", { name: "Submit answer" }));

    expect(mutateAsync).toHaveBeenCalledTimes(1);
    expect(mutateAsync).toHaveBeenCalledWith({
      commentId: "q-1",
      answers: [
        { question_id: "scope", option_ids: ["all"] },
        { question_id: "fields", option_ids: ["items", "refund"] },
      ],
    });
  });

  it("leaves Enter on Back and the tabs to the buttons themselves", () => {
    renderEntry(questionEntry());
    const card = screen.getByTestId("agent-question-card");
    fireEvent.keyDown(card, { key: "1" });
    fireEvent.click(screen.getByRole("button", { name: "Next" }));
    fireEvent.click(screen.getByRole("checkbox", { name: /Items/ }));

    // Both questions are answered; Enter on Back or a tab must not submit.
    fireEvent.keyDown(screen.getByRole("button", { name: "Back" }), { key: "Enter" });
    fireEvent.keyDown(screen.getAllByRole("tab")[0]!, { key: "Enter" });
    expect(mutateAsync).not.toHaveBeenCalled();

    // Enter on the card itself still submits.
    fireEvent.keyDown(card, { key: "Enter" });
    expect(mutateAsync).toHaveBeenCalledTimes(1);
  });

  it("says so when the answer is saved but the agent did not start", async () => {
    mutateAsync.mockResolvedValue({ agent_started: false });
    renderEntry(questionEntry({ question: { questions: [questionEntry().question!.questions[0]!] } }));
    fireEvent.click(screen.getByRole("radio", { name: /All orders/ }));
    fireEvent.click(screen.getByRole("button", { name: "Submit answer" }));
    await vi.waitFor(() => expect(toastWarning).toHaveBeenCalledTimes(1));
    expect(String(toastWarning.mock.calls[0]![0])).toContain("Reply in the thread");
  });

  it("needs a written answer once Other is chosen", () => {
    renderEntry(questionEntry({
      question: { questions: [questionEntry().question!.questions[0]!] },
    }));
    fireEvent.click(screen.getByRole("radio", { name: /Other/ }));
    const submit = screen.getByRole("button", { name: "Submit answer" }) as HTMLButtonElement;
    expect(submit.disabled).toBe(true);
    fireEvent.change(screen.getByRole("textbox", { name: "Write your answer" }), { target: { value: " only paid orders " } });
    fireEvent.click(submit);
    expect(mutateAsync).toHaveBeenCalledWith({
      commentId: "q-1",
      answers: [{ question_id: "scope", option_ids: [], other: "only paid orders" }],
    });
  });

  it("collapses an answered question and shows what was chosen", () => {
    const answer: TimelineEntry = {
      type: "comment",
      id: "a-1",
      actor_type: "member",
      actor_id: "user-1",
      actor_name: "Bohan",
      content: "Answered the question: ...",
      parent_id: "q-1",
      created_at: "2026-12-16T08:01:00Z",
      question_answer: {
        question_comment_id: "q-1",
        answers: [
          { question_id: "scope", option_ids: ["filtered"] },
          { question_id: "fields", option_ids: ["refund"], other: undefined },
        ],
      },
    };
    const question = questionEntry({ question_answered_at: "2026-12-16T08:01:00Z", question_answer_comment_id: "a-1" });
    renderEntry(question, [question, answer]);
    expect(screen.queryByTestId("agent-question-card")).toBeNull();
    const toggle = screen.getByRole("button", { name: /Answered by Bohan/ });
    fireEvent.click(toggle);
    expect(screen.getByText("Current filter")).toBeTruthy();
    expect(screen.getByText("Refund status")).toBeTruthy();
  });

  it("renders an answer as a summary of the question it answers", () => {
    const question = questionEntry({ question_answered_at: "2026-12-16T08:01:00Z", question_answer_comment_id: "a-1" });
    const answer: TimelineEntry = {
      type: "comment",
      id: "a-1",
      actor_type: "member",
      actor_id: "user-1",
      content: "Answered the question: markdown",
      parent_id: "q-1",
      created_at: "2026-12-16T08:01:00Z",
      question_answer: { question_comment_id: "q-1", answers: [{ question_id: "scope", option_ids: ["filtered"] }, { question_id: "fields", option_ids: ["items"] }] },
    };
    renderEntry(answer, [question, answer]);
    expect(screen.getByText("Answered Elon's question")).toBeTruthy();
    expect(screen.queryByText("Answered the question: markdown")).toBeNull();
  });

  it("falls back to the Markdown copy without a readable question", () => {
    renderEntry(questionEntry({ question: null }));
    expect(screen.getByTestId("markdown").textContent).toBe("markdown copy of the question");
    expect(screen.queryByTestId("agent-question-card")).toBeNull();
  });
});

describe("issue question header chip", () => {
  it("counts open questions and jumps to the oldest", () => {
    const onJump = vi.fn();
    const open1 = questionEntry({ id: "q-1" });
    const open2 = questionEntry({ id: "q-2" });
    const answered = questionEntry({ id: "q-3", question_answered_at: "2026-12-16T08:01:00Z" });
    const deleted = questionEntry({ id: "q-4", deleted_at: "2026-12-16T08:02:00Z" });
    renderWithI18n(<IssueQuestionHeaderChip timeline={[open1, answered, open2, deleted]} onJump={onJump} />);
    fireEvent.click(screen.getByTestId("issue-question-header-chip"));
    expect(screen.getByTestId("issue-question-header-chip").textContent).toContain("2");
    expect(onJump).toHaveBeenCalledWith("q-1");
  });

  it("hides with nothing open", () => {
    const { container } = renderWithI18n(<IssueQuestionHeaderChip timeline={[]} onJump={vi.fn()} />);
    expect(container.textContent).toBe("");
  });
});

const TASK = "turn-1";

function comment(content: string) {
  return {
    id: `comment-${content.length}`, issue_id: "issue", author_type: "member", author_id: "user",
    content, type: "comment", parent_id: null, created_at: "2026-10-26T12:00:10Z",
    updated_at: "2026-10-26T12:00:10Z", reactions: [], attachments: [], issue_revision: null,
  };
}

function question(overrides: Partial<AgentQuestion> = {}): AgentQuestion {
  return {
    id: "q1",
    question: "Which checkout should this land in?",
    options: [{ label: "Web", description: "The Next.js app" }, { label: "Mobile" }],
    multiSelect: false,
    ...overrides,
  } as AgentQuestion;
}

const plan: AgentQuestion = {
  id: "plan",
  question: "Approve this plan?",
  detail: "1. Read the fork\n2. Wire the card",
  options: [{ label: "Approve" }, { label: "Keep planning" }],
  multiSelect: false,
  intent: { kind: "plan-review", approve: "Approve" },
};

function render(
  questions: AgentQuestion[],
  submit?: (drafts: readonly AgentAnswerDraft[]) => Promise<void>,
  questionSeq?: number,
  draftKey?: `ask:${string}`,
) {
  const client = new QueryClient({ defaultOptions: { queries: { retry: false }, mutations: { retry: false } } });
  renderWithI18n(
    <QueryClientProvider client={client}>
      <AgentQuestionCard
        issueId="issue"
        taskId={TASK}
        questions={questions}
        submit={submit}
        questionSeq={questionSeq}
        draftKey={draftKey}
      />
    </QueryClientProvider>,
  );
  return client;
}

beforeEach(() => {
  useAskDraftStore.setState({ drafts: {} });
});

afterEach(() => {
  cleanup();
  vi.clearAllMocks();
  useAskDraftStore.setState({ drafts: {} });
});

describe("AgentQuestionCard", () => {
  it("shows the question with its options and descriptions", () => {
    render([question()]);
    expect(screen.getByText("Which checkout should this land in?")).toBeInTheDocument();
    expect(screen.getByRole("radio", { name: /Web/ })).toBeInTheDocument();
    expect(screen.getByText("The Next.js app")).toBeInTheDocument();
    expect(screen.getByText("Pick one")).toBeInTheDocument();
  });

  it("answers a pick with the option's own label, steered into the running turn", async () => {
    vi.mocked(api.createTaskSupplement).mockResolvedValue(comment("Web") as never);
    render([question()]);
    fireEvent.click(screen.getByRole("radio", { name: /Web/ }));
    fireEvent.click(screen.getByRole("button", { name: "Answer" }));
    // No explicit mode: an answer wants the server's default (steer).
    await waitFor(() => expect(api.createTaskSupplement).toHaveBeenCalledWith(
      "issue", TASK, "Web", expect.any(String), undefined,
    ));
  });

  it("sends the member's own words when they do not pick an option", async () => {
    vi.mocked(api.createTaskSupplement).mockResolvedValue(comment("Neither") as never);
    render([question()]);
    fireEvent.change(screen.getByPlaceholderText("Or write your own answer"), { target: { value: "Neither — use the CLI" } });
    fireEvent.click(screen.getByRole("button", { name: "Answer" }));
    await waitFor(() => expect(api.createTaskSupplement).toHaveBeenCalledWith(
      "issue", TASK, "Neither — use the CLI", expect.any(String), undefined,
    ));
  });

  it("offers a checkbox per option when the backend allows several", () => {
    render([question({ multiSelect: true })]);
    expect(screen.getByRole("checkbox", { name: /Web/ })).toBeInTheDocument();
    expect(screen.getByText("Pick any")).toBeInTheDocument();
  });

  it("keeps the answer button disabled until there is something to send", () => {
    render([question()]);
    expect(screen.getByRole("button", { name: "Answer" })).toBeDisabled();
  });

  it("shows the plan and approves with exactly the label the daemon matches", async () => {
    vi.mocked(api.createTaskSupplement).mockResolvedValue(comment("Approve") as never);
    render([plan]);
    expect(screen.getByTestId("plan-detail")).toHaveTextContent("1. Read the fork");
    fireEvent.click(screen.getByRole("button", { name: "Approve plan" }));
    await waitFor(() => expect(api.createTaskSupplement).toHaveBeenCalledWith(
      "issue", TASK, "Approve", expect.any(String), undefined,
    ));
  });

  it("sends a revision request as the member's words", async () => {
    vi.mocked(api.createTaskSupplement).mockResolvedValue(comment("Split step 2") as never);
    render([plan]);
    fireEvent.change(screen.getByPlaceholderText("Your answer"), { target: { value: "Split step 2" } });
    fireEvent.click(screen.getByRole("button", { name: "Request changes" }));
    await waitFor(() => expect(api.createTaskSupplement).toHaveBeenCalledWith(
      "issue", TASK, "Split step 2", expect.any(String), undefined,
    ));
  });

  it("fences the answer to the ask's own sequence when the card knows it", async () => {
    vi.mocked(api.answerNativeQuestion).mockResolvedValue(comment("Web") as never);
    render([question()], undefined, 7);
    fireEvent.click(screen.getByRole("radio", { name: /Web/ }));
    fireEvent.click(screen.getByRole("button", { name: "Answer" }));
    await waitFor(() => expect(api.answerNativeQuestion).toHaveBeenCalledWith(
      "issue", TASK, 7, "Web", expect.any(String),
    ));
    expect(api.createTaskSupplement).not.toHaveBeenCalled();
  });

  it("fences a plan approval to the ask's sequence with exactly the approve label", async () => {
    vi.mocked(api.answerNativeQuestion).mockResolvedValue(comment("Approve") as never);
    render([plan], undefined, 3);
    fireEvent.click(screen.getByRole("button", { name: "Approve plan" }));
    await waitFor(() => expect(api.answerNativeQuestion).toHaveBeenCalledWith(
      "issue", TASK, 3, "Approve", expect.any(String),
    ));
    expect(api.createTaskSupplement).not.toHaveBeenCalled();
  });

  it("reuses the draft's request id after a transport failure", async () => {
    vi.mocked(api.answerNativeQuestion)
      .mockRejectedValueOnce(new Error("network"))
      .mockResolvedValue(comment("Web") as never);
    render([question()], undefined, 7);
    fireEvent.click(screen.getByRole("radio", { name: /Web/ }));
    fireEvent.click(screen.getByRole("button", { name: "Answer" }));
    await screen.findByRole("alert");
    fireEvent.click(screen.getByRole("button", { name: "Answer" }));

    await waitFor(() => expect(api.answerNativeQuestion).toHaveBeenCalledTimes(2));
    const [first, second] = vi.mocked(api.answerNativeQuestion).mock.calls;
    expect(second?.[4]).toBe(first?.[4]);
    expect(await screen.findByText("Answer sent")).toBeInTheDocument();
  });

  it("reports a send that failed instead of claiming it went through", async () => {
    vi.mocked(api.createTaskSupplement).mockRejectedValue(new Error("nope"));
    render([question()]);
    fireEvent.click(screen.getByRole("radio", { name: /Web/ }));
    fireEvent.click(screen.getByRole("button", { name: "Answer" }));
    expect(await screen.findByRole("alert")).toHaveTextContent("Could not send your answer. Try again.");
    expect(screen.queryByText("Answer sent")).not.toBeInTheDocument();
  });

  it("marks the answer as sent once the server took it", async () => {
    vi.mocked(api.createTaskSupplement).mockResolvedValue(comment("Web") as never);
    render([question()]);
    fireEvent.click(screen.getByRole("radio", { name: /Web/ }));
    fireEvent.click(screen.getByRole("button", { name: "Answer" }));
    expect(await screen.findByText("Answer sent")).toBeInTheDocument();
    expect(screen.queryByRole("button", { name: "Answer" })).not.toBeInTheDocument();
  });

  it("hands the drafts to a caller-supplied transport and leaves the supplement alone", async () => {
    const submit = vi.fn().mockResolvedValue(undefined);
    render([question()], submit);
    fireEvent.click(screen.getByRole("radio", { name: /Web/ }));
    fireEvent.click(screen.getByRole("button", { name: "Answer" }));

    await waitFor(() => expect(submit).toHaveBeenCalledWith([{ selected: [0], text: "" }]));
    expect(api.createTaskSupplement).not.toHaveBeenCalled();
    expect(await screen.findByText("Answer sent")).toBeInTheDocument();
  });

  it("reports the transport's refusal message rather than the generic one", async () => {
    const submit = vi.fn().mockRejectedValue(new Error("the question card is no longer open"));
    render([question()], submit);
    fireEvent.click(screen.getByRole("radio", { name: /Web/ }));
    fireEvent.click(screen.getByRole("button", { name: "Answer" }));

    expect(await screen.findByRole("alert")).toHaveTextContent(
      "the question card is no longer open",
    );
    expect(screen.queryByText("Answer sent")).not.toBeInTheDocument();
  });

  it("does not submit a form that has nothing in it", async () => {
    const submit = vi.fn().mockResolvedValue(undefined);
    render([question()], submit);
    const [other] = screen.getAllByRole("textbox");
    fireEvent.keyDown(other!, { key: "Enter" });
    expect(submit).not.toHaveBeenCalled();
  });

  it("grows the free-text field and keeps line breaks in the posted answer", async () => {
    const submit = vi.fn().mockResolvedValue(undefined);
    render([question()], submit);
    const [other] = screen.getAllByRole("textbox");
    expect(other!.tagName).toBe("TEXTAREA");
    fireEvent.change(other!, { target: { value: "line one\nline two" } });
    fireEvent.click(screen.getByRole("button", { name: "Answer" }));
    await waitFor(() => expect(submit).toHaveBeenCalledWith([
      { selected: [], text: "line one\nline two" },
    ]));
  });

  it("submits on Cmd+Enter and keeps a plain Enter as a newline", async () => {
    const submit = vi.fn().mockResolvedValue(undefined);
    render([question()], submit);
    const [other] = screen.getAllByRole("textbox");
    fireEvent.change(other!, { target: { value: "two lines" } });
    // A plain Enter inserts a newline: the form does not submit.
    fireEvent.keyDown(other!, { key: "Enter" });
    expect(submit).not.toHaveBeenCalled();
    fireEvent.keyDown(other!, { key: "Enter", metaKey: true });
    await waitFor(() => expect(submit).toHaveBeenCalledTimes(1));
  });

  it("restores the draft after remount and clears it on send", async () => {
    const submit = vi.fn().mockResolvedValue(undefined);
    const view = render([question()], submit, undefined, "ask:card-9");
    const [other] = screen.getAllByRole("textbox");
    fireEvent.change(other!, { target: { value: "half an answer" } });
    fireEvent.click(screen.getByRole("radio", { name: /Web/ }));
    expect(useAskDraftStore.getState().getAnswers("ask:card-9")).toEqual([
      { selected: [0], text: "half an answer" },
    ]);

    // Navigate away (unmount) and back: the draft is still there.
    view.unmount();
    cleanup();
    render([question()], submit, undefined, "ask:card-9");
    expect(screen.getAllByRole("textbox")[0]).toHaveValue("half an answer");
    expect(screen.getByRole("radio", { name: /Web/ })).toBeChecked();

    fireEvent.click(screen.getByRole("button", { name: "Answer" }));
    await waitFor(() => expect(submit).toHaveBeenCalled());
    expect(useAskDraftStore.getState().getDraft("ask:card-9")).toBeUndefined();
  });

  it("shows the remaining count against the 2000-character cap", () => {
    render([question()], undefined, undefined, "ask:card-9");
    expect(screen.getByText("0 / 2000")).toBeInTheDocument();
  });
});
