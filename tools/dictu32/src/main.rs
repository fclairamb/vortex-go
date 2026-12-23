//! A file whose dictionary layouts have u32 codes. The writer picks the width of the codes from
//! the limit of the dictionary, before it sees a value, so a small file has them too.
//!
//!     cargo run --release -q -- ../../testdata/fixtures/compat/0.99.0/dict_u32.vortex

use std::env;

use vortex::VortexSessionDefault;
use vortex::array::IntoArray;
use vortex::array::arrays::{PrimitiveArray, StructArray, VarBinViewArray};
use vortex::buffer::ByteBufferMut;
use vortex::error::VortexResult;
use vortex::file::{WriteOptionsSessionExt, WriteStrategyBuilder};
use vortex::session::VortexSession;

const ROWS: i64 = 30_000;

#[tokio::main]
async fn main() -> VortexResult<()> {
    let path = env::args().nth(1).expect("usage: dictu32 <file>");
    let strings = VarBinViewArray::from_iter_nullable_str(
        (0..ROWS).map(|i| (i % 11 != 0).then(|| format!("value-{:04}-of-the-dictionary", i * 7 % 300))),
    );
    let ints = PrimitiveArray::from_option_iter(
        (0..ROWS).map(|i| (i % 13 != 0).then(|| i * 7919 % 500 * 1_000_003)),
    );
    let rows = StructArray::from_fields(&[("s", strings.into_array()), ("i", ints.into_array())])?
        .into_array();
    let session = VortexSession::default();
    let strategy = WriteStrategyBuilder::from_session(&session)
        .with_dict_max_len(100_000)
        .build();
    let mut out = ByteBufferMut::empty();
    session
        .write_options()
        .with_strategy(strategy)
        .write(&mut out, rows.to_array_stream())
        .await?;
    std::fs::write(path, out.as_slice())?;
    Ok(())
}
