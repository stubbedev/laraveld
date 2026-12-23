package laravel

import (
	"path/filepath"
	"reflect"
	"testing"

	"github.com/stubbedev/laraveld/internal/testfs"
)

func TestScanModels(t *testing.T) {
	t.Parallel()

	dir := t.TempDir()
	testfs.Mkdir(t, filepath.Join(dir, "app", "Http", "Models"))
	testfs.Mkdir(t, filepath.Join(dir, "app", "Modules", "Billing", "Models"))

	writeUserAndInvoiceModels(t, dir)

	checkUserModel(t, mustFindModel(t, scanModelsByName(t, dir), "User"))

	testfs.Mkdir(t, filepath.Join(dir, "app", "Models"))
	testfs.Write(t, filepath.Join(dir, "app", "Models", "Payment.php"), `<?php
namespace App\Models;
use Illuminate\Database\Eloquent\Model;
class Payment extends Model
{
    protected $table = 'payments';
    protected function casts(): array
    {
        return ['amount' => 'integer', 'paid_at' => 'datetime'];
    }
}
`)

	got := scanModelsByName(t, dir)

	pay := mustFindModel(t, got, "Payment")
	if pay.Casts["amount"] != "integer" || pay.Casts["paid_at"] != "datetime" {
		t.Errorf("Payment casts() method not extracted: %v", pay.Casts)
	}

	inv := mustFindModel(t, got, "Invoice")
	if inv.Class != "App\\Modules\\Billing\\Models\\Invoice" {
		t.Errorf("Invoice class = %q", inv.Class)
	}

	if len(inv.Relations) != 1 || inv.Relations[0].Type != "belongsTo" {
		t.Errorf("Invoice relations = %v", inv.Relations)
	}
}

// writeUserAndInvoiceModels writes a braceless-namespace User with $-sigil
// properties and a chained relation, and a modular-app Invoice with belongsTo.
func writeUserAndInvoiceModels(t *testing.T, dir string) {
	t.Helper()

	testfs.Write(t, filepath.Join(dir, "app", "Http", "Models", "User.php"), `<?php
namespace App\Http\Models;
use Illuminate\Foundation\Auth\User as Authenticatable;
class User extends Authenticatable
{
    protected $table = 'users';
    protected $fillable = ['name', 'email'];
    protected $casts = ['verified_at' => 'datetime', 'active' => 'bool'];
    public function posts()
    {
        return $this->hasMany(Post::class)->latest();
    }
}
`)
	testfs.Write(t, filepath.Join(dir, "app", "Modules", "Billing", "Models", "Invoice.php"), `<?php
namespace App\Modules\Billing\Models;
use App\Http\Models\BaseModel;
class Invoice extends BaseModel
{
    protected $table = 'invoices';
    public function customer()
    {
        return $this->belongsTo(\App\Http\Models\Customer::class, 'customer_id');
    }
}
`)
}

// scanModelsByName scans a fresh project at dir and indexes models by name.
func scanModelsByName(t *testing.T, dir string) map[string]Model {
	t.Helper()

	got := map[string]Model{}
	for _, info := range testProject(t, dir).Models().Models {
		got[info.Name] = info
	}

	return got
}

func mustFindModel(t *testing.T, got map[string]Model, name string) Model {
	t.Helper()

	info, found := got[name]
	if !found {
		t.Fatalf("%s model not found; found %d models", name, len(got))
	}

	return info
}

func checkUserModel(t *testing.T, user Model) {
	t.Helper()

	if user.Class != "App\\Http\\Models\\User" {
		t.Errorf("User class = %q", user.Class)
	}

	if user.Table != "users" {
		t.Errorf("User table = %q", user.Table)
	}

	if len(user.Fillable) != 2 || user.Fillable[0] != "name" {
		t.Errorf("User fillable = %v", user.Fillable)
	}

	if user.Casts["verified_at"] != "datetime" || user.Casts["active"] != "bool" {
		t.Errorf("User casts = %v", user.Casts)
	}

	if len(user.Relations) != 1 || user.Relations[0].Type != "hasMany" || user.Relations[0].Method != "posts" {
		t.Errorf("User relations = %v", user.Relations)
	}
}

func TestScanModelsReadsPHP84Syntax(t *testing.T) {
	t.Parallel()

	dir := t.TempDir()
	testfs.Mkdir(t, filepath.Join(dir, "app", "Models"))
	testfs.Write(t, filepath.Join(dir, "app", "Models", "Product.php"), `<?php
namespace App\Models;
use Illuminate\Database\Eloquent\Model;
class Product extends Model
{
    protected $table = 'products';
    public string $label { get => strtoupper($this->name); }
    protected $fillable = ['name'];
}
`)

	product := mustFindModel(t, scanModelsByName(t, dir), "Product")
	if product.Class != "App\\Models\\Product" || product.Table != "products" ||
		!reflect.DeepEqual(product.Fillable, []string{"name"}) {
		t.Errorf("Product = %+v; want class App\\Models\\Product, table products, fillable [name]", product)
	}
}

func TestScanModelsMergesTheCastsMethodOverTheProperty(t *testing.T) {
	t.Parallel()

	dir := t.TempDir()
	testfs.Mkdir(t, filepath.Join(dir, "app", "Models"))
	testfs.Write(t, filepath.Join(dir, "app", "Models", "Order.php"), `<?php
namespace App\Models;
use Illuminate\Database\Eloquent\Model;
class Order extends Model
{
    protected $casts = ['total' => 'integer', 'meta' => 'array'];
    protected function casts(): array
    {
        return ['total' => 'float', 'paid_on' => 'date'];
    }
}
`)

	want := map[string]string{"total": "float", "meta": "array", "paid_on": "date"}
	if order := mustFindModel(t, scanModelsByName(t, dir), "Order"); !reflect.DeepEqual(order.Casts, want) {
		t.Errorf("Order casts = %v; want %v", order.Casts, want)
	}
}

func TestScanModelsSkipsClassesThatShareOnlyMemberNamesWithModels(t *testing.T) {
	t.Parallel()

	dir := t.TempDir()
	testfs.Mkdir(t, filepath.Join(dir, "app", "Sorts"))
	testfs.Write(t, filepath.Join(dir, "app", "Sorts", "UserSort.php"), `<?php
namespace App\Sorts;
class UserSort extends Sort
{
    const CREATED_AT = 'created_at';
    protected Table $table;
}
`)

	if got := scanModelsByName(t, dir); len(got) != 0 {
		t.Errorf("models = %v; want none", got)
	}
}

func TestScanModelsListsTheReadableCastsOfAPartlyReadableArray(t *testing.T) {
	t.Parallel()

	dir := t.TempDir()
	testfs.Mkdir(t, filepath.Join(dir, "app", "Models"))
	testfs.Write(t, filepath.Join(dir, "app", "Models", "Parcel.php"), `<?php
namespace App\Models;
use Illuminate\Database\Eloquent\Model;
class Parcel extends Model
{
    protected $casts = ['weight' => 'float', ...Shipment::CASTS];
    protected function casts(): array
    {
        return ['sent_on' => 'date', ...parent::casts()];
    }
}
`)

	want := map[string]string{"weight": "float", "sent_on": "date"}
	if parcel := mustFindModel(t, scanModelsByName(t, dir), "Parcel"); !reflect.DeepEqual(parcel.Casts, want) {
		t.Errorf("Parcel casts = %v; want %v", parcel.Casts, want)
	}
}

func TestScanModelsSkipsAClassWhoseCastsMethodReturnsNoArray(t *testing.T) {
	t.Parallel()

	dir := t.TempDir()
	testfs.Mkdir(t, filepath.Join(dir, "app", "Rules"))
	testfs.Write(t, filepath.Join(dir, "app", "Rules", "CastRule.php"), `<?php
namespace App\Rules;
use App\Models\User;
class CastRule extends Rule
{
    public function casts(): array
    {
        return $this->resolve(User::class);
    }
}
`)

	if got := scanModelsByName(t, dir); len(got) != 0 {
		t.Errorf("models = %v; want none", got)
	}
}

func TestScanModelsOmitsAPropertyCastTheCastsMethodOverridesUnreadably(t *testing.T) {
	t.Parallel()

	dir := t.TempDir()
	testfs.Mkdir(t, filepath.Join(dir, "app", "Models"))
	testfs.Write(t, filepath.Join(dir, "app", "Models", "Invoice.php"), `<?php
namespace App\Models;
use Illuminate\Database\Eloquent\Model;
class Invoice extends Model
{
    protected $casts = ['total' => 'integer', 'paid' => 'bool'];
    protected function casts(): array
    {
        return ['total' => $this->totalCast(), 'due_at' => 'timestamp'];
    }
}
`)

	want := map[string]string{"paid": "bool", "due_at": "timestamp"}
	if invoice := mustFindModel(t, scanModelsByName(t, dir), "Invoice"); !reflect.DeepEqual(invoice.Casts, want) {
		t.Errorf("Invoice casts = %v; want %v", invoice.Casts, want)
	}
}
