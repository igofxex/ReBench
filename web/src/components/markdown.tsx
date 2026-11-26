"use client";

import React from "react";
import ReactMarkdown, { type Components } from "react-markdown";
import remarkGfm from "remark-gfm";

function buildComponents(compact: boolean): Components {
  return {
    h1: (props) => {
      const { node, ...rest } = props;
      void node;
      return (
        <h1
          className={`mt-4 mb-2 border-b border-border pb-1.5 font-semibold text-foreground ${
            compact ? "text-sm" : "text-lg"
          }`}
          {...rest}
        />
      );
    },
    h2: (props) => {
      const { node, ...rest } = props;
      void node;
      return (
        <h2
          className={`mt-3.5 mb-1.5 border-b border-border/60 pb-1 font-semibold text-foreground ${
            compact ? "text-xs" : "text-base"
          }`}
          {...rest}
        />
      );
    },
    h3: (props) => {
      const { node, ...rest } = props;
      void node;
      return (
        <h3
          className={`mt-3 mb-1 font-semibold text-teal-800 dark:text-teal-300 ${
            compact ? "text-xs" : "text-sm"
          }`}
          {...rest}
        />
      );
    },
    h4: (props) => {
      const { node, ...rest } = props;
      void node;
      return <h4 className="mt-2 mb-1 text-xs font-semibold text-foreground/90" {...rest} />;
    },
    p: (props) => {
      const { node, ...rest } = props;
      void node;
      return <p className="leading-relaxed [overflow-wrap:anywhere]" {...rest} />;
    },
    ul: (props) => {
      const { node, ...rest } = props;
      void node;
      return <ul className="my-1.5 list-disc space-y-1 pl-5 [overflow-wrap:anywhere]" {...rest} />;
    },
    ol: (props) => {
      const { node, ...rest } = props;
      void node;
      return <ol className="my-1.5 list-decimal space-y-1 pl-5 [overflow-wrap:anywhere]" {...rest} />;
    },
    li: (props) => {
      const { node, ...rest } = props;
      void node;
      return <li className="leading-relaxed [overflow-wrap:anywhere]" {...rest} />;
    },
    strong: (props) => {
      const { node, ...rest } = props;
      void node;
      return <strong className="font-semibold text-foreground" {...rest} />;
    },
    a: (props) => {
      const { node, ...rest } = props;
      void node;
      return (
        <a
          className="text-primary underline underline-offset-2 hover:opacity-80 [overflow-wrap:anywhere]"
          target="_blank"
          rel="noreferrer"
          {...rest}
        />
      );
    },
    hr: (props) => {
      const { node, ...rest } = props;
      void node;
      return <hr className="my-3 border-border" {...rest} />;
    },
    blockquote: (props) => {
      const { node, ...rest } = props;
      void node;
      return (
        <blockquote
          className="my-2 rounded-r-md border-l-2 border-teal-500/60 bg-teal-50/60 dark:bg-teal-500/10 px-3 py-1.5 text-muted-foreground [overflow-wrap:anywhere]"
          {...rest}
        />
      );
    },
    pre: (props) => {
      const { node, ...rest } = props;
      void node;
      return (
        <pre
          className="my-2 max-h-96 overflow-auto rounded-lg border border-border bg-slate-900 p-3 font-mono text-[11px] leading-relaxed text-teal-100"
          {...rest}
        />
      );
    },
    code: (props) => {
      const { node, className, children, ...rest } = props;
      void node;
      const isBlock = /language-/.test(className || "") || String(children).includes("\n");
      if (isBlock) {
        return (
          <code className={`font-mono text-[11px] ${className || ""}`} {...rest}>
            {children}
          </code>
        );
      }
      return (
        <code
          className="rounded border border-teal-500/20 bg-teal-50/80 dark:bg-teal-500/15 px-1 py-0.5 font-mono text-[0.88em] text-teal-800 dark:text-teal-200 [overflow-wrap:anywhere]"
          {...rest}
        >
          {children}
        </code>
      );
    },
    table: (props) => {
      const { node, ...rest } = props;
      void node;
      return (
        <div className="my-2 overflow-x-auto rounded-lg border border-border">
          <table className="w-full border-collapse text-xs" {...rest} />
        </div>
      );
    },
    thead: (props) => {
      const { node, ...rest } = props;
      void node;
      return <thead className="bg-muted/50" {...rest} />;
    },
    th: (props) => {
      const { node, ...rest } = props;
      void node;
      return <th className="border-b border-border px-2.5 py-1.5 text-left font-semibold text-foreground" {...rest} />;
    },
    td: (props) => {
      const { node, ...rest } = props;
      void node;
      return <td className="border-t border-border/70 px-2.5 py-1.5 align-top [overflow-wrap:anywhere]" {...rest} />;
    },
  };
}

const DEFAULT_COMPONENTS = buildComponents(false);
const COMPACT_COMPONENTS = buildComponents(true);

export function Markdown({ text, compact = false }: { text: string; compact?: boolean }) {
  if (!text) return null;
  return (
    <div
      className={`min-w-0 space-y-2 text-foreground [&>*:first-child]:mt-0 [&>*:last-child]:mb-0 ${
        compact ? "text-xs" : "text-sm"
      }`}
    >
      <ReactMarkdown remarkPlugins={[remarkGfm]} components={compact ? COMPACT_COMPONENTS : DEFAULT_COMPONENTS}>
        {text}
      </ReactMarkdown>
    </div>
  );
}
