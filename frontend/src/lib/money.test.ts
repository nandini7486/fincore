import { compareAmounts, formatINR, parseAmount } from "./money";

describe("parseAmount mirrors the API's money.Parse", () => {
  it.each([
    ["1", "1.00"],
    ["0.5", "0.50"],
    ["0.01", "0.01"],
    ["2000.00", "2000.00"],
    ["10000000", "10000000.00"],
    ["10000000.00", "10000000.00"],
  ])("accepts %s", (input, want) => {
    expect(parseAmount(input)).toBe(want);
  });

  it.each([
    "", "0", "0.0", "0.00", "-1", "+1", "1e3", "1.005", "1.", ".5", "007", "01.00",
    "1,000", " 1", "1 ", "10000000.01", "99999999", "١٢٣", "１", "NaN", "Infinity", "0x10",
  ])("refuses %j", (input) => {
    expect(parseAmount(input)).toBeNull();
  });
});

describe("formatINR", () => {
  it.each([
    ["0.00", "₹0.00"],
    ["999.00", "₹999.00"],
    ["1000.00", "₹1,000.00"],
    ["100000.00", "₹1,00,000.00"],
    ["12345678.90", "₹1,23,45,678.90"],
    ["-50.5", "-₹50.50"],
  ])("%s -> %s", (input, want) => {
    expect(formatINR(input)).toBe(want);
  });
});

it("compares amounts as decimals, not text", () => {
  expect(compareAmounts("9.00", "10.00")).toBe(-1);
  expect(compareAmounts("10.00", "10.00")).toBe(0);
  expect(compareAmounts("100.00", "99.99")).toBe(1);
});
