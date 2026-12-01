import CustomerScreen from "./screens/customer";
import CustomerEditor from "./screens/customer-edit";
import Customers from "./screens/customers";
import OpenAccountScreen from "./screens/open";
import PlanEditor from "./screens/plan";
import Plans from "./screens/plans";
import ResellerScreen from "./screens/reseller";
import ResellerEditor from "./screens/reseller-edit";
import Resellers from "./screens/resellers";
import Suspensions from "./screens/suspensions";
import Usage from "./screens/usage";
import BillingSettings from "./settings/billing";
import EmailSettings from "./settings/emails";
import GeneralSettings from "./settings/general";
import { withScreenWords } from "./words";

/**
 * The module's screens and settings pages, each with the words of the
 * module's screens. They load together the first time one is opened, so
 * the module's entry, which the shell loads before it renders, names one
 * file for all of them rather than one for each.
 */
export const screens = {
  customers: withScreenWords(Customers),
  open: withScreenWords(OpenAccountScreen),
  customer: withScreenWords(CustomerScreen),
  customerEdit: withScreenWords(CustomerEditor),
  plans: withScreenWords(Plans),
  plan: withScreenWords(PlanEditor),
  resellers: withScreenWords(Resellers),
  reseller: withScreenWords(ResellerScreen),
  resellerEdit: withScreenWords(ResellerEditor),
  usage: withScreenWords(Usage),
  suspensions: withScreenWords(Suspensions),
  emails: withScreenWords(EmailSettings),
  billing: withScreenWords(BillingSettings),
  general: withScreenWords(GeneralSettings),
};
