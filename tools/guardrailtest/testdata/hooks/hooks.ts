import { useState } from "react";

export function useHookTest(on: boolean) {
  if (on) {
    useState(0);
  }
}
