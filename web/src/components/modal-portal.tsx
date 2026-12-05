"use client";

import React, { useEffect, useState } from "react";
import { createPortal } from "react-dom";

/**
 * Renders overlays directly under document.body so parent CSS animations,
 * overflow rules, or sticky headers never clip or constrain fixed modals.
 */
export function ModalPortal({ children }: { children: React.ReactNode }) {
  const [mounted, setMounted] = useState(false);

  useEffect(() => {
    setMounted(true);
  }, []);

  if (!mounted || typeof document === "undefined") {
    return null;
  }
  return createPortal(children, document.body);
}
