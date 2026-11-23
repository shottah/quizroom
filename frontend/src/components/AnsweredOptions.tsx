import type { S } from "../api/client";
import { letter } from "../hooks";
import { optionTag, type Kind } from "../lib/verdict";
import { InlineText, RichText } from "./RichText";

type Feedback = S["OptionFeedback"];

function optionClass(o: Feedback, kind: Kind): string {
  if (o.correct && !o.chosen && kind !== "single") return "opt correct missed";
  if (o.correct) return "opt correct";
  if (o.chosen) return "opt chosen-wrong";
  return "opt dim";
}

/** Options after answering, in the order shown, with tags, traps and explanations. */
export function AnsweredOptions({ options, kind }: { options: Feedback[]; kind: Kind }) {
  return (
    <ul className="options answered">
      {options.map((o, i) => {
        const tag = optionTag(o, kind);
        return (
          <li key={o.id} className={optionClass(o, kind)}>
            <div className="opt-line">
              <span className="mark" aria-hidden="true">
                {o.correct ? "✓" : o.chosen ? "✗" : ""}
              </span>
              <span className="letter">{letter(i)}</span>
              <span className="opt-text">
                <InlineText text={o.text} />
              </span>
              {tag ? <span className={tag === "you missed this" ? "tag missed" : "tag"}>{tag}</span> : null}
            </div>
            {o.mistake && !o.chosen ? (
              <p className="trap">
                {o.on_list ? "Trap from your list: " : "Trap: "}
                <InlineText text={o.mistake} />
              </p>
            ) : null}
            <RichText text={o.explanation} className="expl" />
          </li>
        );
      })}
    </ul>
  );
}
