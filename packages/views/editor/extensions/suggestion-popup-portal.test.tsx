import { Extension, Editor } from "@tiptap/core";
import { EditorContent } from "@tiptap/react";
import StarterKit from "@tiptap/starter-kit";
import { Suggestion, type SuggestionProps } from "@tiptap/suggestion";
import { PluginKey } from "@tiptap/pm/state";
import { forwardRef, useImperativeHandle } from "react";
import { afterEach, describe, expect, it } from "vitest";
import { act, render, screen, waitFor } from "@testing-library/react";
import { PortalContainerProvider } from "@multica/ui/components/ui/portal-container";
import { createSuggestionPopupRender } from "./suggestion-popup";

interface TestItem {
  id: string;
  label: string;
}

interface TestListRef {
  onKeyDown: (props: { event: KeyboardEvent }) => boolean;
}

interface TestListProps {
  items: TestItem[];
  command: (item: TestItem) => void;
}

const TestSuggestionList = forwardRef<TestListRef, TestListProps>(
  function TestSuggestionList({ items, command }, ref) {
    useImperativeHandle(ref, () => ({
      onKeyDown: () => false,
    }));

    return (
      <div data-testid="suggestion-popup">
        {items.map((item) => (
          <button key={item.id} type="button" onClick={() => command(item)}>
            {item.label}
          </button>
        ))}
      </div>
    );
  },
);

let editor: Editor | null = null;

afterEach(() => {
  act(() => {
    editor?.destroy();
  });
  editor = null;
  document.body.innerHTML = "";
});

function makeEditor(char: "@" | "/", portalContainer?: HTMLElement | null) {
  const pluginKey = new PluginKey(`test-${char}-suggestion`);
  const item = char === "@"
    ? { id: "u1", label: "Alice" }
    : { id: "s1", label: "ship" };

  const TestSuggestionExtension = Extension.create({
    name: `testSuggestion${char}`,
    addProseMirrorPlugins() {
      return [
        Suggestion<TestItem, TestItem>({
          editor: this.editor,
          char,
          pluginKey,
          items: () => [item],
          command: ({ editor: ed, range, props }) => {
            ed.commands.insertContentAt(range, `${char}${props.label}`);
          },
          render: createSuggestionPopupRender<TestItem, TestItem, TestListRef, TestListProps>({
            pluginKey,
            component: TestSuggestionList,
            getProps: (props: SuggestionProps<TestItem, TestItem>) => ({
              items: props.items,
              command: props.command,
            }),
            onKeyDown: (ref, props) => ref?.onKeyDown(props) ?? false,
          }),
        }),
      ];
    },
  });

  editor = new Editor({
    extensions: [StarterKit, TestSuggestionExtension],
    content: "",
  });
  render(
    <PortalContainerProvider container={portalContainer ?? null}>
      <EditorContent editor={editor} />
    </PortalContainerProvider>,
  );
  return editor;
}

async function triggerSuggestion(ed: Editor, text: string) {
  await act(async () => {
    ed.commands.focus("end");
    ed.commands.insertContent(text);
  });
  await waitFor(() => {
    expect(screen.getByTestId("suggestion-popup")).toBeInTheDocument();
  });
}

describe("createSuggestionPopupRender portal container", () => {
  it("lands the popup in the provider container", async () => {
    const container = document.createElement("div");
    document.body.appendChild(container);
    const ed = makeEditor("@", container);
    await triggerSuggestion(ed, "@a");
    expect(container.querySelector("[data-testid='suggestion-popup']")).toBeInTheDocument();
  });
});
